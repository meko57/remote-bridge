package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"vdsbridge/internal/agent/execs"
	"vdsbridge/internal/memx"
	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
)

// Backend executes session-bound operations (desktop, user-context exec/jobs).
// In service mode it forwards to the helper process in the user's session;
// in `run` mode it calls the handlers in-process.
type Backend interface {
	Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error)
	// Ensure waits up to wait for a usable session helper (trying to wake the session).
	Ensure(ctx context.Context, wait time.Duration) error
	Status() proto.HelperStatus
}

// SessionControl is implemented by the service-mode session manager.
type SessionControl interface {
	Status() proto.SessionStatus
	AttachConsole() error
}

type Options struct {
	Home    string
	Backend Backend
	Sess    SessionControl
	Logger  *log.Logger
}

type Server struct {
	Home    string
	Backend Backend
	Sess    SessionControl
	CA      *pki.CA
	Clients *pki.Registry
	Tokens  *pki.TokenStore
	SysJobs *execs.Jobs
	Audit   *Audit
	Log     *log.Logger
	Feed    *Feed    // recent activity, read by the live viewer
	Control *Control // pause switch

	srvCert tls.Certificate
	mux     *http.ServeMux

	cfgMu    sync.Mutex
	cfg      Config
	cfgMtime time.Time
	cfgCheck time.Time

	failMu sync.Mutex
	fails  map[string][]time.Time
}

// EnsurePKI creates the CA and server certificate if needed.
func EnsurePKI(home string, cfg Config) (*pki.CA, tls.Certificate, bool, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, tls.Certificate{}, false, err
	}
	host, _ := os.Hostname()
	ca, created, err := pki.LoadOrCreateCA(home, "VdsBridge CA "+host)
	if err != nil {
		return nil, tls.Certificate{}, false, err
	}
	dns := []string{host, "vdsbridge"}
	ips := []net.IP{net.ParseIP("127.0.0.1")}
	for _, s := range LocalIPs() {
		ips = append(ips, net.ParseIP(s))
	}
	if cfg.PublicHost != "" {
		if ip := net.ParseIP(cfg.PublicHost); ip != nil {
			ips = append(ips, ip)
		} else {
			dns = append(dns, cfg.PublicHost)
		}
	}
	cert, err := pki.LoadOrCreateServerCert(home, ca, dns, ips)
	return ca, cert, created, err
}

func NewServer(o Options) (*Server, error) {
	if o.Home == "" {
		o.Home = Home()
	}
	if o.Logger == nil {
		o.Logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	if o.Backend == nil {
		o.Backend = noBackend{}
	}
	cfg, err := LoadConfig(ConfigPath(o.Home))
	if err != nil {
		return nil, err
	}
	ca, cert, _, err := EnsurePKI(o.Home, cfg)
	if err != nil {
		return nil, fmt.Errorf("PKI hazırlanamadı: %w", err)
	}
	reg, err := pki.OpenRegistry(RegistryPath(o.Home))
	if err != nil {
		return nil, err
	}
	aud, err := NewAudit(filepath.Join(LogDir(o.Home), "audit.log"))
	if err != nil {
		return nil, err
	}
	s := &Server{
		Home: o.Home, Backend: o.Backend, Sess: o.Sess, CA: ca, Clients: reg,
		Tokens:  pki.OpenTokenStore(TokensPath(o.Home)),
		SysJobs: execs.NewJobs("s", JobsDir(o.Home, "system"), "system"),
		Audit:   aud, Log: o.Logger, srvCert: cert, cfg: cfg, mux: http.NewServeMux(),
		fails: map[string][]time.Time{},
		Feed:  NewFeed(600),
	}
	s.Control = NewControl(o.Home, s.onControl)
	s.routes()
	return s, nil
}

// onControl records pause/resume in the activity feed and the audit log.
func (s *Server) onControl(st proto.ControlState) {
	sum := "Devam edildi: Claude yeniden işlem yapabilir"
	if st.Paused {
		sum = "DURDURULDU: Claude'un tüm işlemleri engellendi"
		if st.By != "" {
			sum += " (" + st.By + ")"
		}
		if st.Reason != "" {
			sum += ": " + st.Reason
		}
	}
	s.Feed.Add(proto.Activity{ID: s.Feed.NextID(), Phase: "event", Kind: "control", Summary: sum})
	s.Audit.Log(AuditEntry{IP: "-", Method: "CONTROL", Path: "/v1/control", Status: 200, Detail: sum})
}

// Config returns the current configuration, re-reading the file when it changes.
func (s *Server) Config() Config {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if time.Since(s.cfgCheck) < 2*time.Second {
		return s.cfg
	}
	s.cfgCheck = time.Now()
	if st, err := os.Stat(ConfigPath(s.Home)); err == nil && !st.ModTime().Equal(s.cfgMtime) {
		if c, err := LoadConfig(ConfigPath(s.Home)); err == nil {
			s.cfg, s.cfgMtime = c, st.ModTime()
		} else {
			s.Log.Printf("config okunamadı, eski ayar sürüyor: %v", err)
		}
	}
	return s.cfg
}

func (s *Server) files() *Files { return &Files{Roots: s.Config().FileRoots, Home: s.Home} }

func (s *Server) featureOn(name string) bool {
	f := s.Config().Features
	switch name {
	case "exec":
		return f.Exec
	case "files":
		return f.Files
	case "desktop":
		return f.Desktop
	case "clipboard":
		return f.Desktop && f.Clipboard
	}
	return true
}

// ---- listener hardening ----

type limitedListener struct {
	net.Listener
	s   *Server
	sem chan struct{}
}

type limitedConn struct {
	net.Conn
	once sync.Once
	rel  func()
}

func (c *limitedConn) Close() error {
	c.once.Do(c.rel)
	return c.Conn.Close()
}

func (l *limitedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		if !ipAllowed(l.s.Config().AllowedIPs, net.ParseIP(host)) {
			l.s.Audit.Log(AuditEntry{IP: host, Method: "TCP", Path: "-", Status: 0, Detail: "ip izin listesinde değil, bağlantı kapatıldı"})
			c.Close()
			continue
		}
		select {
		case l.sem <- struct{}{}:
		default:
			c.Close() // too many concurrent connections
			continue
		}
		// bound the TLS handshake + header read; cleared once a request is active
		c.SetDeadline(time.Now().Add(20 * time.Second))
		return &limitedConn{Conn: c, rel: func() { <-l.sem }}, nil
	}
}

func ipAllowed(list []string, ip net.IP) bool {
	if len(list) == 0 {
		return true
	}
	if ip == nil {
		return false
	}
	for _, e := range list {
		e = strings.TrimSpace(e)
		if strings.Contains(e, "/") {
			if _, n, err := net.ParseCIDR(e); err == nil && n.Contains(ip) {
				return true
			}
		} else if p := net.ParseIP(e); p != nil && p.Equal(ip) {
			return true
		}
	}
	return false
}

// Serve listens on the configured address until ctx is cancelled.
func (s *Server) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.Config().Listen)
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	lim := &limitedListener{Listener: ln, s: s, sem: make(chan struct{}, 64)}
	tlsLn := tls.NewListener(lim, pki.ServerTLS(s.srvCert, s.CA))
	srv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
		ConnState: func(c net.Conn, st http.ConnState) {
			if st == http.StateActive {
				c.SetDeadline(time.Time{})
			}
		},
	}
	go s.Control.Watch(ctx)
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(sc) != nil {
			srv.Close()
		}
	}()
	s.Log.Printf("dinleniyor: %s (TLS 1.3, mTLS)", ln.Addr())
	err := srv.Serve(tlsLn)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) Close() { s.Audit.Close() }

// ---- middleware ----

type reqCtx struct {
	client, fp, ip, detail string
	source                 string // mcp | cli | viewer | "" (X-Vds-Source)
	actID                  uint64 // id of the activity "start" entry, if one was published
	quiet                  bool   // not shown in the activity feed
}

// cleanSource accepts only the known front-end names; anything else is recorded as "other".
func cleanSource(v string) string {
	switch v = strings.ToLower(strings.TrimSpace(v)); v {
	case "":
		return ""
	case "mcp", "cli", "viewer":
		return v
	}
	return "other"
}

// actStart publishes a "start" entry (what is about to happen) so a viewer can show it while
// the call runs. The "end" entry that route() adds afterwards carries the same id.
func (s *Server) actStart(r *http.Request, summary string, actions []proto.InputAction) {
	rc := reqInfo(r)
	if rc.quiet {
		return
	}
	rc.actID = s.Feed.NextID()
	s.Feed.Add(proto.Activity{ID: rc.actID, Phase: "start", Kind: kindOf(r.URL.Path), Source: rc.source, Client: rc.client,
		Summary: truncate(summary, 400), Actions: feedActions(actions)})
}

type ctxKey struct{}

func reqInfo(r *http.Request) *reqCtx {
	if v, ok := r.Context().Value(ctxKey{}).(*reqCtx); ok {
		return v
	}
	return &reqCtx{}
}

func setDetail(r *http.Request, format string, a ...any) {
	reqInfo(r).detail = truncate(fmt.Sprintf(format, a...), 400)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	rc     *http.ResponseController

	ctx        context.Context // cancelled with cause ErrPaused when the pause switch interrupts the call
	pausedBody func() []byte
	hdrDone    bool
	rewrite    bool // an error caused by the pause is answered as 423 "paused"
	rewritten  bool
	errBuf     []byte // start of an error body, for the activity feed
}

func (w *statusWriter) WriteHeader(c int) {
	if !w.hdrDone && c >= 400 && w.ctx != nil && context.Cause(w.ctx) == ErrPaused && w.pausedBody != nil {
		c, w.rewrite = http.StatusLocked, true
	}
	w.hdrDone = true
	w.status = c
	w.ResponseWriter.WriteHeader(c)
}
func (w *statusWriter) Write(p []byte) (int, error) {
	if w.rc != nil {
		w.rc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	}
	if !w.hdrDone {
		w.hdrDone = true
	}
	if w.rewrite {
		if w.rewritten {
			return len(p), nil
		}
		w.rewritten = true
		body := w.pausedBody()
		w.errBuf = append(w.errBuf[:0], body...)
		n, err := w.ResponseWriter.Write(body)
		w.bytes += int64(n)
		if err != nil {
			return 0, err
		}
		return len(p), nil
	}
	if w.status >= 400 && len(w.errBuf) < 1024 {
		w.errBuf = append(w.errBuf, p[:min(len(p), 1024-len(w.errBuf))]...)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func remoteIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, format string, a ...any) {
	writeJSON(w, status, proto.APIError{Error: fmt.Sprintf(format, a...), Code: code})
}

// fail maps typed errors to HTTP responses.
func fail(w http.ResponseWriter, err error) {
	var fe *FsError
	var oe *proto.OpError
	switch {
	case errors.As(err, &fe):
		writeErr(w, fe.Status, fe.Code, "%s", fe.Msg)
	case errors.As(err, &oe):
		st := oe.Status
		if st == 0 {
			st = http.StatusBadRequest
		}
		writeErr(w, st, "op_error", "%s", oe.Msg)
	default:
		writeErr(w, http.StatusInternalServerError, "internal", "%v", err)
	}
}

func (s *Server) route(pattern string, auth bool, feature string, h http.HandlerFunc) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rc := &reqCtx{ip: remoteIP(r), source: cleanSource(r.Header.Get(proto.HeaderSource))}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		sw.rc = http.NewResponseController(w)
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, rc))
		path := r.URL.Path
		kind := kindOf(path)
		viewerRead := rc.source == "viewer" && r.Method == "GET"
		rc.quiet = kind == "" || viewerRead
		defer func() {
			if rec := recover(); rec != nil {
				s.Log.Printf("panic %s %s: %v", r.Method, path, rec)
				if sw.bytes == 0 {
					writeErr(sw, 500, "panic", "iç hata")
				}
				sw.status = 500
			}
			ms := time.Since(start).Milliseconds()
			if !rc.quiet || sw.bytes > 32<<10 {
				memx.Touch()
			}
			// the viewer polls several times a second: only failures reach the audit log
			if path != "/v1/activity" && !(viewerRead && sw.status < 400) {
				s.Audit.Log(AuditEntry{Client: rc.client, FP: rc.fp, IP: rc.ip, Source: rc.source, Method: r.Method, Path: path,
					Status: sw.status, Ms: ms, Bytes: sw.bytes, Detail: rc.detail})
			}
			if !rc.quiet && rc.client != "" {
				errText := ""
				if sw.status >= 400 {
					var ae proto.APIError
					if json.Unmarshal(sw.errBuf, &ae) == nil {
						errText = truncate(ae.Error, 300)
					}
				}
				id := rc.actID
				if id == 0 {
					id = s.Feed.NextID()
				}
				sum := rc.detail
				if sum == "" {
					sum = kind
				}
				s.Feed.Add(proto.Activity{ID: id, Phase: "end", Kind: kind, Source: rc.source, Client: rc.client,
					Summary: sum, Status: sw.status, Ms: ms, Error: errText})
			}
		}()
		if auth {
			if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
				writeErr(sw, http.StatusUnauthorized, "no_cert", "istemci sertifikası gerekli (önce VdsBridge uygulamasından eşleştirin)")
				return
			}
			fp := pki.Fingerprint(r.TLS.PeerCertificates[0])
			c, ok := s.Clients.Lookup(fp)
			if !ok {
				rc.fp = fp[:16]
				writeErr(sw, http.StatusForbidden, "revoked", "bu istemci yetkili değil veya iptal edildi")
				return
			}
			rc.client, rc.fp = c.Name, fp[:16]
			s.Clients.Touch(fp, rc.ip)
		}
		if feature != "" && !s.featureOn(feature) {
			writeErr(sw, http.StatusForbidden, "feature_off", "bu özellik VDS yapılandırmasında kapalı: %s", feature)
			return
		}
		if auth && !pauseExempt(r.Method, path, rc.source) {
			ctx, release, err := s.Control.Enter(r.Context())
			if err != nil {
				rc.detail = "durduruldu: istek reddedildi"
				writeErr(sw, http.StatusLocked, "paused", "%s", pausedMessage(s.Control.State()))
				return
			}
			defer release()
			sw.ctx = ctx
			sw.pausedBody = func() []byte {
				b, _ := json.Marshal(proto.APIError{Error: pausedMessage(s.Control.State()), Code: "paused"})
				return append(b, '\n')
			}
			r = r.WithContext(ctx)
		}
		h(sw, r)
	})
}

func (s *Server) routes() {
	s.route("GET /v1/ping", true, "", s.handlePing)
	s.route("GET /v1/info", true, "", s.handleInfo)
	s.route("POST /v1/pair", false, "", s.handlePair)

	s.route("POST /v1/exec", true, "exec", s.handleExec)
	s.route("POST /v1/jobs", true, "exec", s.handleJobs)

	s.route("GET /v1/fs/list", true, "files", s.handleFsList)
	s.route("GET /v1/fs/stat", true, "files", s.handleFsStat)
	s.route("GET /v1/fs/download", true, "files", s.handleFsDownload)
	s.route("PUT /v1/fs/upload", true, "files", s.handleFsUpload)
	s.route("POST /v1/fs/ops", true, "files", s.handleFsOps)

	s.route("GET /v1/desktop/screenshot", true, "desktop", s.handleScreenshot)
	s.route("POST /v1/desktop/input", true, "desktop", s.handleInput)
	s.route("GET /v1/desktop/display", true, "desktop", s.handleDisplay)
	s.route("GET /v1/desktop/windows", true, "desktop", s.handleWindows)
	s.route("POST /v1/desktop/windows", true, "desktop", s.handleWindowAction)
	s.route("GET /v1/desktop/clipboard", true, "clipboard", s.handleClipboardGet)
	s.route("PUT /v1/desktop/clipboard", true, "clipboard", s.handleClipboardSet)

	s.route("GET /v1/activity", true, "", s.handleActivity)
	s.route("GET /v1/control", true, "", s.handleControlGet)
	s.route("POST /v1/control", true, "", s.handleControlSet)

	s.route("GET /v1/session/status", true, "", s.handleSessionStatus)
	s.route("POST /v1/session/attach-console", true, "desktop", s.handleAttachConsole)
}

// ---- pairing rate limit ----

func (s *Server) pairBlocked(ip string) bool {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	cut := time.Now().Add(-10 * time.Minute)
	keep := s.fails[ip][:0]
	for _, t := range s.fails[ip] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	s.fails[ip] = keep
	return len(keep) >= 5
}

func (s *Server) pairFailed(ip string) {
	s.failMu.Lock()
	s.fails[ip] = append(s.fails[ip], time.Now())
	s.failMu.Unlock()
}

// ---- backend used when no session helper exists ----

type noBackend struct{}

func (noBackend) Call(context.Context, string, any, []byte) (json.RawMessage, []byte, error) {
	return nil, nil, &proto.OpError{Status: http.StatusServiceUnavailable, Msg: "masaüstü oturumu yok"}
}
func (noBackend) Ensure(context.Context, time.Duration) error {
	return &proto.OpError{Status: http.StatusServiceUnavailable, Msg: "masaüstü oturumu yok"}
}
func (noBackend) Status() proto.HelperStatus {
	return proto.HelperStatus{Mode: "none", Detail: "oturum yardımcısı yapılandırılmadı"}
}
