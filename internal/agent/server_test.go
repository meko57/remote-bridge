package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
)

// ---- harness ----

type harness struct {
	t    *testing.T
	srv  *Server
	addr string
	home string
	n    int
}

func startServer(t *testing.T, mutate func(*Config), be Backend) *harness {
	t.Helper()
	home := t.TempDir()
	cfg := DefaultConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	if err := SaveConfig(ConfigPath(home), cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(Options{Home: home, Backend: be, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.ServeListener(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done; srv.Close() })
	return &harness{t: t, srv: srv, addr: ln.Addr().String(), home: home}
}

type resp struct {
	Status int
	Body   []byte
	H      http.Header
}

func (r resp) into(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("json çözülemedi: %v: %s", err, r.Body)
	}
}

func (r resp) code() string {
	var e proto.APIError
	_ = json.Unmarshal(r.Body, &e)
	return e.Code
}

func jb(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// anon is a client that trusts the server CA but presents no client certificate.
func (h *harness) anon() *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(h.srv.CA.PEM)
	return &http.Client{
		Timeout:   60 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}, DisableKeepAlives: true},
	}
}

func (h *harness) do(c *http.Client, method, path string, body []byte, hdr map[string]string) resp {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, "https://"+h.addr+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := c.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return resp{Status: r.StatusCode, Body: b, H: r.Header}
}

// pairWith performs the real pairing flow (CSR, single-use token) and returns an mTLS client.
func (h *harness) pairWith(token, name string) (*http.Client, resp) {
	h.t.Helper()
	key, keyPEM, err := pki.NewClientKey()
	if err != nil {
		h.t.Fatal(err)
	}
	csr, err := pki.NewCSR(key, name)
	if err != nil {
		h.t.Fatal(err)
	}
	r := h.do(h.anon(), "POST", "/v1/pair", jb(proto.PairRequest{Token: token, CSR: string(csr), Name: name}), nil)
	if r.Status != 200 {
		return nil, r
	}
	var pr proto.PairResponse
	r.into(h.t, &pr)
	tc, err := pki.ClientTLS([]byte(pr.CA), []byte(pr.Cert), keyPEM)
	if err != nil {
		h.t.Fatal(err)
	}
	return &http.Client{Timeout: 120 * time.Second, Transport: &http.Transport{TLSClientConfig: tc}}, r
}

func (h *harness) pair(name string) *http.Client {
	h.t.Helper()
	tok, err := h.srv.Tokens.New(10 * time.Minute)
	if err != nil {
		h.t.Fatal(err)
	}
	c, r := h.pairWith(tok, name)
	if c == nil {
		h.t.Fatalf("eşleştirme başarısız: %d %s", r.Status, r.Body)
	}
	return c
}

func qs(ep string, kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return ep + "?" + v.Encode()
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func pattern(n int) []byte {
	b := make([]byte, n)
	x := uint32(2463534242)
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	return b
}

// ---- auth / pairing ----

func TestPairingAndAuth(t *testing.T) {
	h := startServer(t, nil, nil)
	anon := h.anon()

	if r := h.do(anon, "GET", "/v1/ping", nil, nil); r.Status != 401 || r.code() != "no_cert" {
		t.Fatalf("sertifikasız ping: %d %s", r.Status, r.Body)
	}
	// no active token → pairing window closed
	if r := h.do(anon, "POST", "/v1/pair", jb(proto.PairRequest{Token: "x", CSR: "y", Name: "a"}), nil); r.Status != 403 || r.code() != "pairing_closed" {
		t.Fatalf("pencere kapalıyken eşleştirme: %d %s", r.Status, r.Body)
	}

	tok, _ := h.srv.Tokens.New(10 * time.Minute)
	if r := h.do(anon, "POST", "/v1/pair", jb(proto.PairRequest{Token: "yanlis", CSR: "y", Name: "a"}), nil); r.Status != 403 || r.code() != "bad_token" {
		t.Fatalf("yanlış jeton: %d %s", r.Status, r.Body)
	}
	c, _ := h.pairWith(tok, "pc-test")
	if c == nil {
		t.Fatal("geçerli jetonla eşleştirme başarısız")
	}
	var ping map[string]any
	r := h.do(c, "GET", "/v1/ping", nil, nil)
	r.into(t, &ping)
	if r.Status != 200 || ping["client"] != "pc-test" {
		t.Fatalf("ping: %d %s", r.Status, r.Body)
	}

	// token is single use
	if c2, r := h.pairWith(tok, "pc-iki"); c2 != nil || r.Status != 403 {
		t.Fatalf("jeton yeniden kullanılabildi: %d %s", r.Status, r.Body)
	}

	// revocation takes effect immediately
	if n := h.srv.Clients.Remove("pc-test"); n != 1 {
		t.Fatalf("Remove = %d", n)
	}
	if r := h.do(c, "GET", "/v1/ping", nil, nil); r.Status != 403 || r.code() != "revoked" {
		t.Fatalf("iptal sonrası ping: %d %s", r.Status, r.Body)
	}
}

func TestPairRateLimit(t *testing.T) {
	h := startServer(t, nil, nil)
	good, _ := h.srv.Tokens.New(10 * time.Minute)
	for i := 0; i < 5; i++ {
		if r := h.do(h.anon(), "POST", "/v1/pair", jb(proto.PairRequest{Token: "kötü", CSR: "y", Name: "a"}), nil); r.Status != 403 {
			t.Fatalf("deneme %d: %d %s", i, r.Status, r.Body)
		}
	}
	// even a valid token is refused once the IP is blocked
	if c, r := h.pairWith(good, "gec"); c != nil || r.Status != 429 {
		t.Fatalf("hız sınırı çalışmadı: %d %s", r.Status, r.Body)
	}
}

func TestForeignCAClientRejected(t *testing.T) {
	h := startServer(t, nil, nil)
	other, _, err := pki.LoadOrCreateCA(t.TempDir(), "yabanci CA")
	if err != nil {
		t.Fatal(err)
	}
	key, keyPEM, _ := pki.NewClientKey()
	csr, _ := pki.NewCSR(key, "sahte")
	certPEM, _, err := other.SignClientCSR(csr, "sahte", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tc, err := pki.ClientTLS(h.srv.CA.PEM, certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: tc, DisableKeepAlives: true}}
	req, _ := http.NewRequest("GET", "https://"+h.addr+"/v1/ping", nil)
	// Go's client does not even offer a certificate whose issuer the server did not
	// advertise, so the request arrives without one (401); a stricter client would be
	// cut off in the handshake. Either way the call must never succeed.
	if r, err := c.Do(req); err == nil {
		defer r.Body.Close()
		if r.StatusCode != 401 && r.StatusCode != 403 {
			t.Fatalf("yabancı CA sertifikası kabul edildi: %d", r.StatusCode)
		}
	}
}

func TestIPAllowList(t *testing.T) {
	h := startServer(t, func(c *Config) { c.AllowedIPs = []string{"10.9.9.9", "192.0.2.0/24"} }, nil)
	req, _ := http.NewRequest("GET", "https://"+h.addr+"/v1/ping", nil)
	if r, err := h.anon().Do(req); err == nil {
		r.Body.Close()
		t.Fatalf("izin listesi dışındaki IP bağlanabildi: %d", r.StatusCode)
	}
	if !ipAllowed([]string{"10.0.0.0/8"}, net.ParseIP("10.2.3.4")) || ipAllowed([]string{"10.0.0.0/8"}, net.ParseIP("11.2.3.4")) {
		t.Fatal("ipAllowed CIDR hatalı")
	}
	if !ipAllowed(nil, net.ParseIP("1.2.3.4")) {
		t.Fatal("boş liste herkese açık olmalı")
	}
}

// ---- exec ----

func TestExecAndJobs(t *testing.T) {
	h := startServer(t, nil, nil)
	c := h.pair("exec")

	r := h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Write-Output 'merhaba çğş'; [Console]::Error.WriteLine('oops'); exit 3", TimeoutSec: 60}), nil)
	var res proto.ExecResult
	r.into(t, &res)
	if r.Status != 200 || res.ExitCode != 3 || !strings.Contains(res.Stdout, "merhaba çğş") || !strings.Contains(res.Stderr, "oops") {
		t.Fatalf("exec: %d %+v", r.Status, res)
	}
	if res.RanAs != "system" || res.Note == "" {
		t.Fatalf("yardımcı yokken SYSTEM'e düşüş belirtilmeli: %+v", res)
	}

	r = h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Start-Sleep 30", TimeoutSec: 1}), nil)
	res = proto.ExecResult{}
	r.into(t, &res)
	if !res.TimedOut || res.DurationMs > 20000 {
		t.Fatalf("zaman aşımı: %+v", res)
	}

	if r := h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "  "}), nil); r.Status != 400 {
		t.Fatalf("boş komut: %d", r.Status)
	}
	if r := h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "1", RunAs: "root"}), nil); r.Status != 400 {
		t.Fatalf("hatalı run_as: %d", r.Status)
	}

	// background job
	r = h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: `1..3 | % { Write-Output "satir$_"; Start-Sleep -Milliseconds 200 }`, Background: true}), nil)
	res = proto.ExecResult{}
	r.into(t, &res)
	if res.JobID == "" || !strings.HasPrefix(res.JobID, "s") {
		t.Fatalf("job_id: %+v", res)
	}
	deadline := time.Now().Add(40 * time.Second)
	for {
		var ji proto.JobInfo
		h.do(c, "POST", "/v1/jobs", jb(proto.JobRequest{Op: "status", ID: res.JobID}), nil).into(t, &ji)
		if ji.State != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("iş bitmedi")
		}
		time.Sleep(200 * time.Millisecond)
	}
	var jo proto.JobOutput
	h.do(c, "POST", "/v1/jobs", jb(proto.JobRequest{Op: "output", ID: res.JobID}), nil).into(t, &jo)
	if !strings.Contains(jo.Output, "satir3") {
		t.Fatalf("iş çıktısı: %q", jo.Output)
	}
	var list []proto.JobInfo
	h.do(c, "POST", "/v1/jobs", jb(proto.JobRequest{Op: "list"}), nil).into(t, &list)
	if len(list) == 0 {
		t.Fatal("iş listesi boş")
	}
	if r := h.do(c, "POST", "/v1/jobs", jb(proto.JobRequest{Op: "status", ID: "s-yok"}), nil); r.Status != 404 {
		t.Fatalf("olmayan iş: %d", r.Status)
	}
}

func TestFeatureSwitch(t *testing.T) {
	h := startServer(t, func(c *Config) { c.Features.Exec = false; c.Features.Files = false }, nil)
	c := h.pair("f")
	if r := h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "1"}), nil); r.Status != 403 || r.code() != "feature_off" {
		t.Fatalf("exec kapalı olmalı: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "GET", qs("/v1/fs/list", "path", `C:\`), nil, nil); r.Status != 403 || r.code() != "feature_off" {
		t.Fatalf("files kapalı olmalı: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "GET", "/v1/ping", nil, nil); r.Status != 200 {
		t.Fatalf("ping her zaman açık olmalı: %d", r.Status)
	}
}

// ---- files ----

func TestFilesTransfer(t *testing.T) {
	h := startServer(t, nil, nil)
	c := h.pair("files")
	work := t.TempDir()
	dst := filepath.Join(work, "alt", "veri.bin")

	data := pattern(16000)
	sum := sha(data)
	hdr := map[string]string{"X-Total-Size": "16000", "X-Sha256": sum}
	r := h.do(c, "PUT", qs("/v1/fs/upload", "path", dst), data, hdr)
	var up proto.UploadResult
	r.into(t, &up)
	if r.Status != 200 || !up.Complete || up.SHA256 != sum || up.Size != 16000 {
		t.Fatalf("yükleme: %d %s", r.Status, r.Body)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, data) {
		t.Fatal("yüklenen içerik farklı")
	}
	if _, err := os.Stat(dst + ".vdspart"); err == nil {
		t.Fatal(".vdspart kalmamalı")
	}

	// overwrite protection
	if r := h.do(c, "PUT", qs("/v1/fs/upload", "path", dst), []byte("x"), nil); r.Status != 409 || r.code() != "exists" {
		t.Fatalf("üzerine yazma koruması: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "PUT", qs("/v1/fs/upload", "path", dst, "overwrite", "1"), []byte("yeni"), nil); r.Status != 200 {
		t.Fatalf("overwrite=1: %d %s", r.Status, r.Body)
	}
	if got, _ := os.ReadFile(dst); string(got) != "yeni" {
		t.Fatalf("overwrite sonrası içerik: %q", got)
	}

	// hash mismatch leaves nothing behind
	bad := filepath.Join(work, "bozuk.bin")
	r = h.do(c, "PUT", qs("/v1/fs/upload", "path", bad), data, map[string]string{"X-Total-Size": "16000", "X-Sha256": strings.Repeat("0", 64)})
	if r.Status != 422 || r.code() != "hash_mismatch" {
		t.Fatalf("hash uyuşmazlığı: %d %s", r.Status, r.Body)
	}
	for _, p := range []string{bad, bad + ".vdspart"} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("hash hatasından sonra kalan dosya: %s", p)
		}
	}

	// resumable upload
	res := filepath.Join(work, "devam.bin")
	big := pattern(20000)
	bsum := sha(big)
	rh := map[string]string{"X-Total-Size": "20000", "X-Sha256": bsum}
	r = h.do(c, "PUT", qs("/v1/fs/upload", "path", res), big[:8000], rh)
	up = proto.UploadResult{}
	r.into(t, &up)
	if r.Status != 200 || up.Complete || up.Size != 8000 {
		t.Fatalf("ilk parça: %d %s", r.Status, r.Body)
	}
	if _, err := os.Stat(res); err == nil {
		t.Fatal("tamamlanmadan hedef dosya oluşmamalı")
	}
	r = h.do(c, "PUT", qs("/v1/fs/upload", "path", res, "offset", "5000"), big[5000:], rh)
	if r.Status != 409 || r.code() != "offset_mismatch" || r.H.Get("X-Part-Size") != "8000" {
		t.Fatalf("yanlış offset: %d %s %v", r.Status, r.Body, r.H)
	}
	r = h.do(c, "PUT", qs("/v1/fs/upload", "path", res, "offset", "8000"), big[8000:], rh)
	up = proto.UploadResult{}
	r.into(t, &up)
	if r.Status != 200 || !up.Complete || up.SHA256 != bsum {
		t.Fatalf("devam: %d %s", r.Status, r.Body)
	}
	if got, _ := os.ReadFile(res); !bytes.Equal(got, big) {
		t.Fatal("devam eden yükleme içeriği farklı")
	}

	// download + range
	r = h.do(c, "GET", qs("/v1/fs/download", "path", res), nil, nil)
	if r.Status != 200 || !bytes.Equal(r.Body, big) {
		t.Fatalf("indirme: %d (%d bayt)", r.Status, len(r.Body))
	}
	r = h.do(c, "GET", qs("/v1/fs/download", "path", res), nil, map[string]string{"Range": "bytes=100-199"})
	if r.Status != 206 || !bytes.Equal(r.Body, big[100:200]) {
		t.Fatalf("range: %d (%d bayt)", r.Status, len(r.Body))
	}
	if r := h.do(c, "GET", qs("/v1/fs/download", "path", filepath.Join(work, "yok")), nil, nil); r.Status != 404 {
		t.Fatalf("olmayan dosya: %d %s", r.Status, r.Body)
	}

	// list / stat / ops
	var fl proto.FileList
	h.do(c, "GET", qs("/v1/fs/list", "path", work), nil, nil).into(t, &fl)
	names := map[string]string{}
	for _, e := range fl.Entries {
		names[e.Name] = e.Type
	}
	if names["alt"] != "dir" || names["devam.bin"] != "file" {
		t.Fatalf("liste: %+v", fl.Entries)
	}
	var st proto.FileStat
	h.do(c, "GET", qs("/v1/fs/stat", "path", res), nil, nil).into(t, &st)
	if !st.Exists || st.Size != 20000 {
		t.Fatalf("stat: %+v", st)
	}
	st = proto.FileStat{}
	h.do(c, "GET", qs("/v1/fs/stat", "path", filepath.Join(work, "yok")), nil, nil).into(t, &st)
	if st.Exists {
		t.Fatal("olmayan yol var görünüyor")
	}
	var op proto.FsOpResult
	h.do(c, "POST", "/v1/fs/ops", jb(proto.FsOpRequest{Op: "hash", Path: res}), nil).into(t, &op)
	if op.SHA256 != bsum {
		t.Fatalf("hash op: %+v", op)
	}
	mv := filepath.Join(work, "tasi", "d.bin")
	if r := h.do(c, "POST", "/v1/fs/ops", jb(proto.FsOpRequest{Op: "copy", Path: res, Dest: mv}), nil); r.Status != 200 {
		t.Fatalf("copy: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "POST", "/v1/fs/ops", jb(proto.FsOpRequest{Op: "copy", Path: res, Dest: mv}), nil); r.Status != 409 {
		t.Fatalf("copy çakışması: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "POST", "/v1/fs/ops", jb(proto.FsOpRequest{Op: "move", Path: mv, Dest: filepath.Join(work, "tasi", "e.bin")}), nil); r.Status != 200 {
		t.Fatalf("move: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "POST", "/v1/fs/ops", jb(proto.FsOpRequest{Op: "delete", Path: filepath.Join(work, "tasi")}), nil); r.Status != 409 || r.code() != "not_empty" {
		t.Fatalf("boş olmayan klasör silme: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "POST", "/v1/fs/ops", jb(proto.FsOpRequest{Op: "delete", Path: filepath.Join(work, "tasi"), Recursive: true}), nil); r.Status != 200 {
		t.Fatalf("özyinelemeli silme: %d %s", r.Status, r.Body)
	}
	if _, err := os.Stat(filepath.Join(work, "tasi")); err == nil {
		t.Fatal("klasör silinmedi")
	}

	// protected paths and relative paths
	for _, p := range []string{`C:\`, os.Getenv("SystemRoot"), h.home} {
		if r := h.do(c, "POST", "/v1/fs/ops", jb(proto.FsOpRequest{Op: "delete", Path: p, Recursive: true}), nil); r.Status != 403 || r.code() != "protected" {
			t.Fatalf("korumalı yol %s silinebildi: %d %s", p, r.Status, r.Body)
		}
	}
	if _, err := os.Stat(os.Getenv("SystemRoot")); err != nil {
		t.Fatal("SystemRoot yok olmuş!")
	}
	if r := h.do(c, "GET", qs("/v1/fs/list", "path", `göreli\yol`), nil, nil); r.Status != 400 {
		t.Fatalf("göreli yol: %d %s", r.Status, r.Body)
	}
}

func TestDirZipAndExtract(t *testing.T) {
	h := startServer(t, nil, nil)
	c := h.pair("zip")
	work := t.TempDir()

	src := filepath.Join(work, "proje")
	os.MkdirAll(filepath.Join(src, "sub", "derin"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("alfa"), 0o644)
	os.WriteFile(filepath.Join(src, "sub", "derin", "b.txt"), []byte("beta çğ"), 0o644)

	r := h.do(c, "GET", qs("/v1/fs/download", "path", src), nil, nil)
	if r.Status != 200 || r.H.Get("X-Vds-Kind") != "dir" {
		t.Fatalf("klasör indirme: %d %v", r.Status, r.H)
	}
	zr, err := zip.NewReader(bytes.NewReader(r.Body), int64(len(r.Body)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(b)
	}
	if got["a.txt"] != "alfa" || got["sub/derin/b.txt"] != "beta çğ" {
		t.Fatalf("zip içeriği: %v", got)
	}

	// upload that zip with extract=1 into a fresh folder
	dest := filepath.Join(work, "cikar")
	r = h.do(c, "PUT", qs("/v1/fs/upload", "path", dest, "extract", "1"), r.Body, nil)
	var up proto.UploadResult
	r.into(t, &up)
	if r.Status != 200 || up.Files != 2 {
		t.Fatalf("extract: %d %s", r.Status, r.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "sub", "derin", "b.txt")); string(b) != "beta çğ" {
		t.Fatalf("açılan içerik: %q", b)
	}
	// extracting over existing files requires overwrite
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, _ := zw.Create("a.txt")
	w.Write([]byte("ALFA"))
	zw.Close()
	if r := h.do(c, "PUT", qs("/v1/fs/upload", "path", dest, "extract", "1"), zbuf.Bytes(), nil); r.Status != 409 {
		t.Fatalf("extract çakışması: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "PUT", qs("/v1/fs/upload", "path", dest, "extract", "1", "overwrite", "1"), zbuf.Bytes(), nil); r.Status != 200 {
		t.Fatalf("extract overwrite: %d %s", r.Status, r.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "a.txt")); string(b) != "ALFA" {
		t.Fatalf("overwrite sonrası: %q", b)
	}
}

func TestZipSlipRejected(t *testing.T) {
	h := startServer(t, nil, nil)
	c := h.pair("slip")
	work := t.TempDir()
	dest := filepath.Join(work, "hedef")

	for _, evil := range []string{`../evil.txt`, `..\evil.txt`, `ok/../../evil.txt`, `C:/evil.txt`, `/evil.txt`} {
		var zbuf bytes.Buffer
		zw := zip.NewWriter(&zbuf)
		w, _ := zw.Create("iyi.txt")
		w.Write([]byte("iyi"))
		w2, _ := zw.Create(evil)
		w2.Write([]byte("kötü"))
		zw.Close()
		r := h.do(c, "PUT", qs("/v1/fs/upload", "path", dest, "extract", "1", "overwrite", "1"), zbuf.Bytes(), nil)
		if r.Status != 422 || r.code() != "unsafe_zip" {
			t.Fatalf("%q reddedilmedi: %d %s", evil, r.Status, r.Body)
		}
		if _, err := os.Stat(filepath.Join(work, "evil.txt")); err == nil {
			t.Fatalf("%q dışarı yazdı", evil)
		}
		if _, err := os.Stat(filepath.Join(dest, "iyi.txt")); err == nil {
			t.Fatalf("%q: reddedilen arşivden kısmi dosya kaldı", evil)
		}
	}
	// not a zip at all
	if r := h.do(c, "PUT", qs("/v1/fs/upload", "path", dest, "extract", "1"), []byte("zip degil"), nil); r.Status != 422 || r.code() != "bad_zip" {
		t.Fatalf("bozuk zip: %d %s", r.Status, r.Body)
	}
}

func TestFileRoots(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	h := startServer(t, func(c *Config) { c.FileRoots = []string{root} }, nil)
	c := h.pair("roots")

	if r := h.do(c, "PUT", qs("/v1/fs/upload", "path", filepath.Join(root, "ok.txt")), []byte("1"), nil); r.Status != 200 {
		t.Fatalf("kök içi yükleme: %d %s", r.Status, r.Body)
	}
	for _, p := range []string{filepath.Join(other, "x.txt"), root + `-kardes\x.txt`, filepath.Join(root, "..", filepath.Base(other), "x.txt")} {
		r := h.do(c, "PUT", qs("/v1/fs/upload", "path", p), []byte("1"), nil)
		if r.Status != 403 || r.code() != "outside_roots" {
			t.Fatalf("kök dışı yazma %s: %d %s", p, r.Status, r.Body)
		}
	}
	if r := h.do(c, "GET", qs("/v1/fs/list", "path", other), nil, nil); r.Status != 403 {
		t.Fatalf("kök dışı listeleme: %d", r.Status)
	}
	if r := h.do(c, "GET", qs("/v1/fs/download", "path", filepath.Join(other, "x")), nil, nil); r.Status != 403 {
		t.Fatalf("kök dışı indirme: %d", r.Status)
	}
}

// ---- helper-routed (desktop / user exec) ----

type fakeBackend struct {
	mu    sync.Mutex
	ready bool
	calls []string
	last  map[string]json.RawMessage
}

func (f *fakeBackend) Call(_ context.Context, op string, args any, _ []byte) (json.RawMessage, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op)
	if f.last == nil {
		f.last = map[string]json.RawMessage{}
	}
	if args != nil {
		f.last[op] = jb(args)
	}
	switch op {
	case "exec":
		return jb(proto.ExecResult{Stdout: "yardimcidan"}), nil, nil
	case "job_start":
		return jb(proto.JobInfo{ID: "u-1", State: "running"}), nil, nil
	case "job_status":
		return jb(proto.JobInfo{ID: "u-1", State: "exited"}), nil, nil
	case "screenshot":
		return jb(proto.ScreenMeta{Mime: "image/png", Width: 2, Height: 2, Scale: 1}), []byte("PNGDATA"), nil
	case "input", "window_action", "clipboard_set":
		return jb(map[string]any{"ok": true}), nil, nil
	case "display":
		return jb(proto.DisplayInfo{Virtual: proto.MonitorInfo{W: 100, H: 50}}), nil, nil
	case "windows":
		return jb([]proto.WindowInfo{{HWND: 7, Title: "Not Defteri"}}), nil, nil
	case "clipboard_get":
		return jb(proto.ClipboardRequest{Text: "pano"}), nil, nil
	}
	return nil, nil, &proto.OpError{Status: 400, Msg: "bilinmeyen op: " + op}
}

func (f *fakeBackend) Ensure(context.Context, time.Duration) error {
	if f.ready {
		return nil
	}
	return &proto.OpError{Status: 503, Msg: "oturum yok"}
}

func (f *fakeBackend) Status() proto.HelperStatus {
	return proto.HelperStatus{Mode: "helper", Ready: f.ready}
}

func TestHelperRouting(t *testing.T) {
	fb := &fakeBackend{ready: true}
	h := startServer(t, nil, fb)
	c := h.pair("desk")

	var res proto.ExecResult
	h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "x"}), nil).into(t, &res)
	if res.Stdout != "yardimcidan" || res.RanAs != "user" {
		t.Fatalf("kullanıcı exec yardımcıya gitmedi: %+v", res)
	}
	res = proto.ExecResult{}
	h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "x", Background: true}), nil).into(t, &res)
	if res.JobID != "u-1" {
		t.Fatalf("arka plan işi: %+v", res)
	}
	var ji proto.JobInfo
	h.do(c, "POST", "/v1/jobs", jb(proto.JobRequest{Op: "status", ID: "u-1"}), nil).into(t, &ji)
	if ji.State != "exited" {
		t.Fatalf("u- işi yardımcıya yönlenmedi: %+v", ji)
	}

	r := h.do(c, "GET", "/v1/desktop/screenshot?max_edge=800&format=jpeg&region=1,2,3,4", nil, nil)
	if r.Status != 200 || r.H.Get("Content-Type") != "image/png" || string(r.Body) != "PNGDATA" {
		t.Fatalf("screenshot: %d %v %q", r.Status, r.H, r.Body)
	}
	meta, _ := base64.StdEncoding.DecodeString(r.H.Get("X-Vds-Meta"))
	var sm proto.ScreenMeta
	_ = json.Unmarshal(meta, &sm)
	if sm.Width != 2 || sm.Mime != "image/png" {
		t.Fatalf("X-Vds-Meta: %s", meta)
	}
	var sa proto.ScreenshotArgs
	_ = json.Unmarshal(fb.last["screenshot"], &sa)
	if sa.MaxEdge != 800 || sa.Format != "jpeg" || len(sa.Region) != 4 || sa.Region[3] != 4 {
		t.Fatalf("screenshot argümanları: %+v", sa)
	}
	if r := h.do(c, "GET", "/v1/desktop/screenshot?region=1,2", nil, nil); r.Status != 400 {
		t.Fatalf("hatalı region: %d", r.Status)
	}

	if r := h.do(c, "POST", "/v1/desktop/input", jb(proto.InputRequest{Actions: []proto.InputAction{{Type: "click", X: 1, Y: 2}}}), nil); r.Status != 200 {
		t.Fatalf("input: %d %s", r.Status, r.Body)
	}
	var wl []proto.WindowInfo
	h.do(c, "GET", "/v1/desktop/windows", nil, nil).into(t, &wl)
	if len(wl) != 1 || wl[0].Title != "Not Defteri" {
		t.Fatalf("windows: %+v", wl)
	}
	if r := h.do(c, "POST", "/v1/desktop/windows", jb(proto.WindowActionRequest{HWND: 7, Action: "focus"}), nil); r.Status != 200 {
		t.Fatalf("window action: %d %s", r.Status, r.Body)
	}
	var cb proto.ClipboardRequest
	h.do(c, "GET", "/v1/desktop/clipboard", nil, nil).into(t, &cb)
	if cb.Text != "pano" {
		t.Fatalf("clipboard get: %+v", cb)
	}
	if r := h.do(c, "PUT", "/v1/desktop/clipboard", jb(proto.ClipboardRequest{Text: "gizli-metin"}), nil); r.Status != 200 {
		t.Fatalf("clipboard set: %d %s", r.Status, r.Body)
	}
	var di proto.DisplayInfo
	h.do(c, "GET", "/v1/desktop/display", nil, nil).into(t, &di)
	if di.Virtual.W != 100 {
		t.Fatalf("display: %+v", di)
	}
	var ss proto.SessionStatus
	h.do(c, "GET", "/v1/session/status", nil, nil).into(t, &ss)
	if !ss.Helper.Ready || ss.Helper.Mode != "helper" {
		t.Fatalf("session status: %+v", ss)
	}
	if r := h.do(c, "POST", "/v1/session/attach-console", nil, nil); r.Status != 501 {
		t.Fatalf("attach-console servis dışında 501 olmalı: %d", r.Status)
	}

	// the audit log must record calls but never the clipboard contents
	h.srv.Audit.Close()
	b, err := os.ReadFile(filepath.Join(LogDir(h.home), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "/v1/desktop/screenshot") || !strings.Contains(string(b), `"client":"desk"`) {
		t.Fatalf("denetim günlüğü eksik:\n%s", b)
	}
	if strings.Contains(string(b), "gizli-metin") {
		t.Fatal("pano içeriği denetim günlüğüne yazılmış")
	}
}

func TestNoSessionDegrades(t *testing.T) {
	fb := &fakeBackend{ready: false}
	h := startServer(t, nil, fb)
	c := h.pair("nosess")

	if r := h.do(c, "GET", "/v1/desktop/screenshot", nil, nil); r.Status != 503 || r.code() != "no_session" {
		t.Fatalf("oturum yokken screenshot: %d %s", r.Status, r.Body)
	}
	var res proto.ExecResult
	h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Write-Output 1"}), nil).into(t, &res)
	if res.RanAs != "system" || res.Note == "" || !strings.Contains(res.Stdout, "1") {
		t.Fatalf("oturum yokken exec SYSTEM'e düşmeli: %+v", res)
	}
	var ss proto.SessionStatus
	h.do(c, "GET", "/v1/session/status", nil, nil).into(t, &ss)
	if ss.Helper.Ready {
		t.Fatalf("hazır görünüyor: %+v", ss)
	}
}

func TestInfo(t *testing.T) {
	h := startServer(t, nil, nil)
	c := h.pair("info")
	var info proto.Info
	h.do(c, "GET", "/v1/info", nil, nil).into(t, &info)
	if info.Hostname == "" || info.OS == "" || info.MemTotal == 0 || len(info.Disks) == 0 || info.Client != "info" || info.Agent != proto.Version {
		t.Fatalf("info: %+v", info)
	}
}
