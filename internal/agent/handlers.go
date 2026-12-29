package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vdsbridge/internal/agent/execs"
	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/zipx"
)

func (s *Server) readJSON(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "geçersiz JSON: %v", err)
		return false
	}
	return true
}

func atoiDef(s string, def int) int {
	if s == "" {
		return def
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

// ---- basic ----

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "version": proto.Version, "time": time.Now().Format(time.RFC3339), "client": reqInfo(r).client})
}

func (s *Server) sessionStatus() proto.SessionStatus {
	if s.Sess != nil {
		return s.Sess.Status()
	}
	return proto.SessionStatus{Helper: s.Backend.Status()}
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	info := CollectInfo()
	info.Features = s.Config().Features
	info.Client = reqInfo(r).client
	info.Session = s.sessionStatus()
	info.Control = s.Control.State()
	writeJSON(w, 200, info)
}

// handleActivity is the viewer's long poll: GET /v1/activity?epoch=E&after=N&wait=S returns the
// feed entries after N (immediately when there are some, otherwise after at most S seconds).
func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, _ := strconv.ParseUint(q.Get("after"), 10, 64)
	epoch := q.Get("epoch")
	wait := time.Duration(atoiDef(q.Get("wait"), 0)) * time.Second
	if wait > 30*time.Second {
		wait = 30 * time.Second
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		items, last, reset, ep, ch := s.Feed.Since(epoch, after)
		if items == nil {
			items = []proto.Activity{}
		}
		batch := proto.ActivityBatch{Epoch: ep, Items: items, Last: last, Reset: reset, Control: s.Control.State()}
		if len(items) > 0 || reset || wait == 0 || epoch == "" {
			writeJSON(w, 200, batch)
			return
		}
		select {
		case <-ch:
		case <-timer.C:
			writeJSON(w, 200, batch)
			return
		case <-r.Context().Done():
			return
		}
	}
}

// pausedMidCall answers 423 when the pause switch interrupted this call (a command that was
// killed on pause must not be reported as an ordinary result).
func (s *Server) pausedMidCall(w http.ResponseWriter, r *http.Request) bool {
	if !errors.Is(context.Cause(r.Context()), ErrPaused) {
		return false
	}
	setDetail(r, "%s [durdurma ile iptal edildi]", reqInfo(r).detail)
	writeErr(w, http.StatusLocked, "paused", "%s", pausedMessage(s.Control.State()))
	return true
}

func (s *Server) handleControlGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Control.State())
}

func (s *Server) handleControlSet(w http.ResponseWriter, r *http.Request) {
	var req proto.ControlRequest
	if !s.readJSON(w, r, &req, 4<<10) {
		return
	}
	rc := reqInfo(r)
	by := rc.client
	if rc.source != "" {
		by += " (" + rc.source + ")"
	}
	reason := truncate(strings.TrimSpace(req.Reason), 200)
	setDetail(r, "control paused=%v %s", req.Paused, reason)
	st, err := s.Control.Set(req.Paused, reason, by)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "durum kaydedilemedi: %v", err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	rc := reqInfo(r)
	if s.pairBlocked(ip) {
		w.Header().Set("Retry-After", "600")
		writeErr(w, http.StatusTooManyRequests, "rate_limited", "çok fazla başarısız eşleştirme denemesi; 10 dakika sonra tekrar deneyin")
		return
	}
	var req proto.PairRequest
	if !s.readJSON(w, r, &req, 64<<10) {
		return
	}
	ok, window := s.Tokens.Consume(strings.TrimSpace(req.Token))
	if !ok {
		s.pairFailed(ip)
		rc.detail = "eşleştirme reddedildi"
		if !window {
			writeErr(w, http.StatusForbidden, "pairing_closed", "%v", pki.ErrNoWindow)
		} else {
			writeErr(w, http.StatusForbidden, "bad_token", "geçersiz veya süresi dolmuş eşleştirme jetonu")
		}
		return
	}
	certPEM, cert, err := s.CA.SignClientCSR([]byte(req.CSR), req.Name, 3*365*24*time.Hour)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_csr", "%v", err)
		return
	}
	c, err := s.Clients.Add(req.Name, pki.Fingerprint(cert))
	if err != nil {
		fail(w, err)
		return
	}
	host, _ := os.Hostname()
	rc.client, rc.fp = c.Name, c.FP[:16]
	rc.detail = "yeni istemci eşleştirildi: " + c.Name
	s.Log.Printf("yeni istemci eşleştirildi: %s (%s) %s", c.Name, c.FP[:16], ip)
	writeJSON(w, 200, proto.PairResponse{Cert: string(certPEM), CA: string(s.CA.PEM), ClientName: c.Name, ServerName: host, FP: c.FP})
}

// ---- exec ----

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	var req proto.ExecRequest
	if !s.readJSON(w, r, &req, 4<<20) {
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "command boş")
		return
	}
	cfg := s.Config()
	runAs := strings.ToLower(req.RunAs)
	if runAs == "" {
		runAs = cfg.DefaultRunAs
	}
	if runAs != "user" && runAs != "system" {
		writeErr(w, http.StatusBadRequest, "bad_request", "run_as: user | system")
		return
	}
	shell := req.Shell
	if shell == "" {
		shell = "powershell"
	}
	setDetail(r, "[%s/%s bg=%v] %s", shell, runAs, req.Background, req.Command)
	s.actStart(r, reqInfo(r).detail, nil)

	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = execs.DefaultTimeout
	}
	if !req.Background && timeout > time.Hour {
		timeout = time.Hour
	}
	note := ""
	useHelper := false
	if runAs == "user" {
		if err := s.Backend.Ensure(r.Context(), 3*time.Second); err == nil {
			useHelper = true
		} else {
			runAs, note = "system", "kullanıcı oturumu yardımcısı hazır değil; komut SYSTEM hesabıyla çalıştırıldı"
		}
	}
	req.TimeoutSec = int(timeout / time.Second)

	if useHelper {
		op := "exec"
		if req.Background {
			op = "job_start"
		}
		raw, _, err := s.Backend.Call(r.Context(), op, req, nil)
		if s.pausedMidCall(w, r) {
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		if req.Background {
			var ji proto.JobInfo
			_ = json.Unmarshal(raw, &ji)
			writeJSON(w, 200, proto.ExecResult{JobID: ji.ID, RanAs: "user", Note: "arka planda başladı; vds_job ile izleyin"})
			return
		}
		var res proto.ExecResult
		_ = json.Unmarshal(raw, &res)
		res.RanAs = "user"
		writeJSON(w, 200, res)
		return
	}

	spec := execs.Spec{Command: req.Command, Shell: req.Shell, Cwd: req.Cwd, Env: req.Env, Timeout: timeout,
		Stdin: req.Stdin, MaxOutput: cfg.MaxExecOutput, TempDir: filepath.Join(s.Home, "tmp")}
	if req.Background {
		ji, err := s.SysJobs.Start(spec)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "start_failed", "%v", err)
			return
		}
		writeJSON(w, 200, proto.ExecResult{JobID: ji.ID, RanAs: "system", Note: strings.TrimSpace("arka planda başladı; vds_job ile izleyin. " + note)})
		return
	}
	res := execs.Run(r.Context(), spec)
	if s.pausedMidCall(w, r) {
		return
	}
	res.RanAs = runAs
	if note != "" {
		res.Note = strings.TrimSpace(res.Note + " " + note)
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	var req proto.JobRequest
	if !s.readJSON(w, r, &req, 64<<10) {
		return
	}
	setDetail(r, "jobs %s %s", req.Op, req.ID)
	user := strings.HasPrefix(req.ID, "u-")
	switch req.Op {
	case "list":
		out := s.SysJobs.List()
		if s.Backend.Status().Ready {
			if raw, _, err := s.Backend.Call(r.Context(), "job_list", nil, nil); err == nil {
				var l []proto.JobInfo
				if json.Unmarshal(raw, &l) == nil {
					out = append(out, l...)
				}
			}
		}
		writeJSON(w, 200, out)
	case "status", "output", "kill":
		if req.ID == "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "id gerekli")
			return
		}
		if user {
			raw, _, err := s.Backend.Call(r.Context(), "job_"+req.Op, req, nil)
			if err != nil {
				fail(w, err)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Write(raw)
			return
		}
		switch req.Op {
		case "status":
			ji, err := s.SysJobs.Status(req.ID)
			if err != nil {
				writeErr(w, 404, "not_found", "%v", err)
				return
			}
			writeJSON(w, 200, ji)
		case "output":
			jo, err := s.SysJobs.Output(req.ID, req.Offset, req.MaxBytes)
			if err != nil {
				writeErr(w, 404, "not_found", "%v", err)
				return
			}
			writeJSON(w, 200, jo)
		case "kill":
			if err := s.SysJobs.Kill(req.ID); err != nil {
				writeErr(w, 409, "kill_failed", "%v", err)
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true})
		}
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", "op: list | status | output | kill")
	}
}

// ---- files ----

func (s *Server) handleFsList(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	setDetail(r, "ls %s", p)
	out, err := s.files().List(p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleFsStat(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	setDetail(r, "stat %s", p)
	out, err := s.files().Stat(p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleFsOps(w http.ResponseWriter, r *http.Request) {
	var req proto.FsOpRequest
	if !s.readJSON(w, r, &req, 64<<10) {
		return
	}
	setDetail(r, "fs %s %s -> %s", req.Op, req.Path, req.Dest)
	out, err := s.files().Op(req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleFsDownload(w http.ResponseWriter, r *http.Request) {
	path, err := s.files().Resolve(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	setDetail(r, "download %s range=%s", path, r.Header.Get("Range"))
	fi, err := os.Stat(path)
	if err != nil {
		fail(w, mapOSErr(err, path))
		return
	}
	if fi.IsDir() {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("X-Vds-Kind", "dir")
		w.WriteHeader(http.StatusOK)
		if err := zipx.WriteZip(w, path); err != nil {
			s.Log.Printf("zip akışı kesildi (%s): %v", path, err)
		}
		return
	}
	f, err := os.Open(path)
	if err != nil {
		fail(w, mapOSErr(err, path))
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Vds-Kind", "file")
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}

type deadlineReader struct {
	r  io.Reader
	rc *http.ResponseController
	d  time.Duration
}

func (d deadlineReader) Read(p []byte) (int, error) {
	d.rc.SetReadDeadline(time.Now().Add(d.d))
	return d.r.Read(p)
}

func (s *Server) handleFsUpload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := s.files()
	dst, err := f.Resolve(q.Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	overwrite, extract := q.Get("overwrite") == "1", q.Get("extract") == "1"
	offset, _ := strconv.ParseInt(q.Get("offset"), 10, 64)
	total := int64(-1)
	if v := r.Header.Get("X-Total-Size"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			total = n
		}
	}
	wantHash := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Sha256")))
	setDetail(r, "upload %s offset=%d total=%d extract=%v overwrite=%v", dst, offset, total, extract, overwrite)

	if f.protected(dst) {
		writeErr(w, http.StatusForbidden, "protected", "korumalı yola yazılamaz: %s", dst)
		return
	}
	if st, err := os.Stat(dst); err == nil {
		if !extract && st.IsDir() {
			writeErr(w, http.StatusConflict, "is_dir", "hedef bir klasör: %s", dst)
			return
		}
		if !extract && !overwrite && offset == 0 {
			writeErr(w, http.StatusConflict, "exists", "hedef zaten var (overwrite gerekir): %s", dst)
			return
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		fail(w, mapOSErr(err, dst))
		return
	}
	part := dst + ".vdspart"
	flag := os.O_WRONLY | os.O_CREATE
	if offset == 0 {
		flag |= os.O_TRUNC
	} else {
		st, err := os.Stat(part)
		size := int64(0)
		if err == nil {
			size = st.Size()
		}
		if err != nil || size != offset {
			w.Header().Set("X-Part-Size", strconv.FormatInt(size, 10))
			writeErr(w, http.StatusConflict, "offset_mismatch", "kısmi dosya boyutu %d, istenen offset %d", size, offset)
			return
		}
	}
	out, err := os.OpenFile(part, flag, 0o644)
	if err != nil {
		fail(w, mapOSErr(err, part))
		return
	}
	if offset > 0 {
		out.Seek(0, io.SeekEnd)
	}
	body := deadlineReader{r: r.Body, rc: http.NewResponseController(w), d: 2 * time.Minute}
	n, copyErr := io.Copy(out, body)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		// keep the part file: the client can resume from its size
		s.Log.Printf("yükleme yarıda kaldı (%s): %v %v", dst, copyErr, closeErr)
		if copyErr == nil {
			copyErr = closeErr
		}
		writeErr(w, http.StatusBadRequest, "interrupted", "yükleme kesildi: %v", copyErr)
		return
	}
	size := offset + n
	if total >= 0 && size < total {
		writeJSON(w, 200, proto.UploadResult{OK: true, Path: dst, Size: size, Complete: false})
		return
	}
	if total >= 0 && size > total {
		os.Remove(part)
		writeErr(w, http.StatusBadRequest, "too_much_data", "beklenenden fazla veri (%d > %d)", size, total)
		return
	}
	sum, _, err := sha256File(part)
	if err != nil {
		fail(w, mapOSErr(err, part))
		return
	}
	if wantHash != "" && sum != wantHash {
		os.Remove(part)
		writeErr(w, http.StatusUnprocessableEntity, "hash_mismatch", "SHA-256 uyuşmuyor (beklenen %s, alınan %s); kısmi dosya silindi", wantHash, sum)
		return
	}
	res := proto.UploadResult{OK: true, Path: dst, Size: size, SHA256: sum, Complete: true}
	if extract {
		cnt, err := extractZip(part, dst, overwrite)
		os.Remove(part)
		if err != nil {
			fail(w, err)
			return
		}
		res.Files = cnt
		writeJSON(w, 200, res)
		return
	}
	if err := os.Rename(part, dst); err != nil {
		fail(w, mapOSErr(err, dst))
		return
	}
	if m := r.Header.Get("X-Mtime"); m != "" {
		if sec, err := strconv.ParseInt(m, 10, 64); err == nil {
			t := time.Unix(sec, 0)
			_ = os.Chtimes(dst, t, t)
		}
	}
	writeJSON(w, 200, res)
}

// ---- desktop ----

func (s *Server) desk(w http.ResponseWriter, r *http.Request, op string, args any, data []byte) (json.RawMessage, []byte, bool) {
	if err := s.Backend.Ensure(r.Context(), 10*time.Second); err != nil {
		var oe *proto.OpError
		if errors.As(err, &oe) {
			writeErr(w, http.StatusServiceUnavailable, "no_session", "%s", oe.Msg)
		} else {
			writeErr(w, http.StatusServiceUnavailable, "no_session", "%v", err)
		}
		return nil, nil, false
	}
	raw, out, err := s.Backend.Call(r.Context(), op, args, data)
	if err != nil {
		fail(w, err)
		return nil, nil, false
	}
	return raw, out, true
}

func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args := proto.ScreenshotArgs{
		Monitor: atoiDef(q.Get("monitor"), 0), MaxEdge: atoiDef(q.Get("max_edge"), 1568),
		Format: q.Get("format"), Quality: atoiDef(q.Get("quality"), 85), Cursor: q.Get("cursor") != "0",
		IfHash: q.Get("if_hash"),
	}
	if args.Format == "" {
		args.Format = "png"
	}
	if reg := q.Get("region"); reg != "" {
		for _, p := range strings.Split(reg, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				writeErr(w, 400, "bad_request", "region: x,y,w,h")
				return
			}
			args.Region = append(args.Region, n)
		}
		if len(args.Region) != 4 {
			writeErr(w, 400, "bad_request", "region: x,y,w,h")
			return
		}
	}
	setDetail(r, "screenshot monitor=%d edge=%d %s", args.Monitor, args.MaxEdge, args.Format)
	if reqInfo(r).source == "viewer" && !s.Backend.Status().Ready {
		// a passive viewer must not trigger session wake-ups: just report that there is no desktop
		writeErr(w, http.StatusServiceUnavailable, "no_session", "masaüstü oturumu yok")
		return
	}
	raw, data, ok := s.desk(w, r, "screenshot", args, nil)
	if !ok {
		return
	}
	var meta proto.ScreenMeta
	_ = json.Unmarshal(raw, &meta)
	w.Header().Set("Content-Type", meta.Mime)
	w.Header().Set("X-Vds-Meta", base64.StdEncoding.EncodeToString(raw))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	var req proto.InputRequest
	if !s.readJSON(w, r, &req, 4<<20) {
		return
	}
	var kinds []string
	for _, a := range req.Actions {
		kinds = append(kinds, a.Type)
	}
	setDetail(r, "input %s", strings.Join(kinds, ","))
	s.actStart(r, reqInfo(r).detail, req.Actions)
	raw, _, ok := s.desk(w, r, "input", req, nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(raw)
}

func (s *Server) passthrough(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _, ok := s.desk(w, r, op, nil, nil)
		if !ok {
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Write(raw)
	}
}

func (s *Server) handleDisplay(w http.ResponseWriter, r *http.Request) {
	s.passthrough("display")(w, r)
}
func (s *Server) handleWindows(w http.ResponseWriter, r *http.Request) {
	s.passthrough("windows")(w, r)
}
func (s *Server) handleClipboardGet(w http.ResponseWriter, r *http.Request) {
	setDetail(r, "clipboard get")
	s.passthrough("clipboard_get")(w, r)
}

func (s *Server) handleWindowAction(w http.ResponseWriter, r *http.Request) {
	var req proto.WindowActionRequest
	if !s.readJSON(w, r, &req, 64<<10) {
		return
	}
	setDetail(r, "window %s %d", req.Action, req.HWND)
	raw, _, ok := s.desk(w, r, "window_action", req, nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(raw)
}

func (s *Server) handleClipboardSet(w http.ResponseWriter, r *http.Request) {
	var req proto.ClipboardRequest
	if !s.readJSON(w, r, &req, 8<<20) {
		return
	}
	sum := sha256.Sum256([]byte(req.Text))
	setDetail(r, "clipboard set len=%d sha=%s", len(req.Text), hex.EncodeToString(sum[:4]))
	raw, _, ok := s.desk(w, r, "clipboard_set", req, nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(raw)
}

// ---- session ----

func (s *Server) handleSessionStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.sessionStatus())
}

func (s *Server) handleAttachConsole(w http.ResponseWriter, r *http.Request) {
	if s.Sess == nil {
		writeErr(w, http.StatusNotImplemented, "unsupported", "bu modda oturum yönetimi yok (servis olarak çalıştırın)")
		return
	}
	if err := s.Sess.AttachConsole(); err != nil {
		writeErr(w, http.StatusConflict, "attach_failed", "%v", err)
		return
	}
	_ = s.Backend.Ensure(r.Context(), 10*time.Second)
	writeJSON(w, 200, s.sessionStatus())
}
