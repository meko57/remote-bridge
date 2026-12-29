// Package viewer is the window of the PC-side VdsBridge app: a small local web server (127.0.0.1
// only, random token, cookie) that streams the VDS screen, the agent's mouse cursor and its action
// log to an application window, offers a Stop button and can record and replay sessions. With a
// Panel it also serves the setup and settings pages (install, pairing, Claude connection).
//
// The viewer only reads: it takes screenshots with cursor drawing off, long-polls the agent's
// activity feed and flips the agent's pause switch. It never sends mouse or keyboard input.
package viewer

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"vdsbridge/internal/client"
	"vdsbridge/internal/memx"
	"vdsbridge/internal/proto"
)

//go:embed web
var webFS embed.FS

const cookieName = "vdsview"

// Quality presets: longest image edge and JPEG quality.
var presets = map[string]struct{ edge, quality int }{
	"low":  {960, 60},
	"mid":  {1280, 70},
	"high": {1920, 80},
}

type Options struct {
	Client  *client.Client // its Source is forced to "viewer"; nil in replay mode
	Name    string         // profile name shown in the title
	FPS     float64        // frames per second while something happens (default 3)
	Quality string         // low | mid | high (default mid)

	Record    bool   // start recording immediately
	RecordDir string // folder that gets one sub-folder per recording
	RecordCap int64  // stop recording after this many bytes (default 2 GiB)

	ReplayDir string // replay a recording instead of watching a VDS
	Log       *log.Logger

	// Panel, when set, adds the setup and settings pages (/setup and /api/panel/*) to the window.
	Panel Panel

	// IdleExit makes the viewer call OnIdle once the window has been connected and then stays
	// disconnected for this long (the user closed the app window). StartGrace is how long to wait
	// for the first connection. Both zero = never. The built-in browser's process exit is the
	// primary signal; this covers a browser that hands its window over to another process.
	IdleExit   time.Duration
	StartGrace time.Duration
	OnIdle     func()
}

// rxActivity is an activity entry as received by the viewer.
type rxActivity struct {
	proto.Activity
	Rx   int64 `json:"rx"`   // PC time (ms since epoch) at which the viewer received it
	Live bool  `json:"live"` // false for the backlog read right after (re)connecting
}

// pageConn is one connected live-view page.
type pageConn struct {
	id     uint64
	hidden bool // minimised or covered: it needs no screen images until it is shown again
}

type Viewer struct {
	opt   Options
	token string
	log   *log.Logger

	mu        sync.Mutex
	subs      map[chan []byte]*pageConn
	nextPage  uint64
	ring      []rxActivity
	frame     []byte
	frameID   uint64
	meta      proto.ScreenMeta
	frameMIME string
	connOK    bool
	connMsg   string
	desktop   string // ready | none | blocked
	ctrl      proto.ControlState
	fps       float64
	quality   string
	host      string
	rec       *recorder
	lastAct   time.Time
	lastChg   time.Time
	pending   map[uint64]bool // activity ids that started and have not ended yet
	wake      chan struct{}   // ends the frame loop's wait early (see poke)

	runCtx       context.Context    // set by Run; the loops of an attached client hang below it
	clientCancel context.CancelFunc // stops the loops of the current client
	panelConns   int                // open /api/panel/events streams (the settings page is open)

	hosts map[string]bool
	port  int
}

func New(opt Options) (*Viewer, error) {
	if opt.Log == nil {
		opt.Log = log.New(os.Stderr, "vdsbridge: ", log.LstdFlags)
	}
	if opt.FPS <= 0 {
		opt.FPS = 3
	}
	if opt.FPS > 10 {
		opt.FPS = 10
	}
	if _, ok := presets[opt.Quality]; !ok {
		opt.Quality = "mid"
	}
	if opt.RecordCap <= 0 {
		opt.RecordCap = 2 << 30
	}
	var tok [16]byte
	if _, err := rand.Read(tok[:]); err != nil {
		return nil, err
	}
	v := &Viewer{opt: opt, token: hex.EncodeToString(tok[:]), log: opt.Log, subs: map[chan []byte]*pageConn{}, wake: make(chan struct{}, 1),
		fps: opt.FPS, quality: opt.Quality, desktop: "ready", pending: map[uint64]bool{}, hosts: map[string]bool{}}
	if opt.Client != nil {
		opt.Client.Source = "viewer"
		v.host = opt.Client.Host()
	}
	return v, nil
}

// Token is the secret that the opening URL carries (once) and that is then kept in a cookie.
func (v *Viewer) Token() string { return v.token }

// Listen opens the local server socket (127.0.0.1, random port unless port > 0).
func (v *Viewer) Listen(port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	v.port = ln.Addr().(*net.TCPAddr).Port
	v.hosts["127.0.0.1:"+strconv.Itoa(v.port)] = true
	v.hosts["localhost:"+strconv.Itoa(v.port)] = true
	return ln, nil
}

// URL is the address to open (contains the one-time token).
func (v *Viewer) URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/?t=%s", v.port, v.token)
}

// Run serves ln and runs the background loops until ctx ends.
func (v *Viewer) Run(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: v.Handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(discard{}, "", 0)}
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(sc) != nil {
			srv.Close()
		}
	}()
	if v.opt.ReplayDir == "" {
		v.mu.Lock()
		v.runCtx = ctx
		c := v.opt.Client
		v.mu.Unlock()
		if c != nil {
			v.startLoops(c)
		}
		if v.opt.Record && c != nil {
			if _, err := v.startRecording(); err != nil {
				v.log.Printf("kayıt başlatılamadı: %v", err)
			}
		}
	}
	if v.opt.IdleExit > 0 && v.opt.OnIdle != nil {
		go v.idleWatch(ctx)
	}
	err := srv.Serve(ln)
	v.stopRecording()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// idleWatch calls OnIdle when no browser window is connected to the event stream any more.
func (v *Viewer) idleWatch(ctx context.Context) {
	grace := v.opt.StartGrace
	if grace <= 0 {
		grace = 2 * time.Minute
	}
	started := time.Now()
	lastSeen := started
	seen := false
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			v.mu.Lock()
			n := len(v.subs) + v.panelConns
			v.mu.Unlock()
			switch {
			case n > 0:
				seen, lastSeen = true, now
			case seen && now.Sub(lastSeen) >= v.opt.IdleExit:
				v.opt.OnIdle()
				return
			case !seen && now.Sub(started) >= grace:
				v.opt.OnIdle()
				return
			}
		}
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// ---- state broadcast ----

// emit sends an event to every connected page (and to the recording).
func (v *Viewer) emit(typ string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	v.mu.Lock()
	rec := v.rec
	msg := []byte("event: " + typ + "\ndata: " + string(b) + "\n\n")
	for ch := range v.subs {
		select {
		case ch <- msg:
		default: // too slow: drop it, the page reconnects and gets the backlog again
			close(ch)
			delete(v.subs, ch)
		}
	}
	v.mu.Unlock()
	skipRec := typ == "rec" || typ == "settings"
	if fm, ok := data.(frameMsg); ok && fm.Changed {
		skipRec = true // the recorder writes changed frames itself, together with their image file
	}
	if rec != nil && !skipRec {
		rec.event(typ, json.RawMessage(b))
	}
}

type helloMsg struct {
	Mode    string             `json:"mode"` // live | replay
	Name    string             `json:"name"`
	Host    string             `json:"host"`
	Conn    connMsg            `json:"conn"`
	Desktop string             `json:"desktop"`
	Control proto.ControlState `json:"control"`
	FPS     float64            `json:"fps"`
	Quality string             `json:"quality"`
	Rec     recMsg             `json:"rec"`
	Frame   *frameMsg          `json:"frame,omitempty"`
	History []rxActivity       `json:"history"`
	Version string             `json:"version"`
	// NoServer: no VDS is paired yet, so there is nothing to watch. Panel: the settings page exists.
	NoServer bool   `json:"no_server,omitempty"`
	Panel    bool   `json:"panel,omitempty"`
	Page     uint64 `json:"page,omitempty"` // this connection's id, for /api/visible
}

type connMsg struct {
	OK  bool   `json:"ok"`
	Msg string `json:"msg,omitempty"`
}

type frameMsg struct {
	N       uint64           `json:"n"`
	Meta    proto.ScreenMeta `json:"meta"`
	Changed bool             `json:"changed"`
}

type recMsg struct {
	On     bool   `json:"on"`
	Dir    string `json:"dir,omitempty"`
	Frames int    `json:"frames,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	Note   string `json:"note,omitempty"`
}

func (v *Viewer) helloLocked() helloMsg {
	h := helloMsg{Mode: "live", Name: v.opt.Name, Host: v.host, Conn: connMsg{OK: v.connOK, Msg: v.connMsg}, Desktop: v.desktop,
		Control: v.ctrl, FPS: v.fps, Quality: v.quality, History: append([]rxActivity(nil), v.ring...), Version: proto.Version,
		Panel: v.opt.Panel != nil}
	if v.opt.ReplayDir != "" {
		h.Mode = "replay"
	} else if v.opt.Client == nil {
		h.NoServer = true
	}
	if v.frame != nil {
		h.Frame = &frameMsg{N: v.frameID, Meta: v.meta}
	}
	if v.rec != nil {
		h.Rec = v.rec.status()
	}
	return h
}

// watchedLocked reports whether somebody can see the screen: a page that is not hidden, or a recording.
func (v *Viewer) watchedLocked() bool {
	if v.rec != nil {
		return true
	}
	for _, p := range v.subs {
		if !p.hidden {
			return true
		}
	}
	return false
}

// poke makes the frame loop look at the screen now instead of at the end of its current wait.
func (v *Viewer) poke() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (v *Viewer) setConn(ok bool, msg string) {
	v.mu.Lock()
	changed := v.connOK != ok || v.connMsg != msg
	v.connOK, v.connMsg = ok, msg
	v.mu.Unlock()
	if changed {
		v.emit("conn", connMsg{OK: ok, Msg: msg})
	}
}

func (v *Viewer) setControl(st proto.ControlState) {
	v.mu.Lock()
	changed := v.ctrl != st
	v.ctrl = st
	v.mu.Unlock()
	if changed {
		v.emit("control", st)
	}
}

// ---- background loops ----

// startLoops runs the activity and screen loops for client c until Detach, a newer Attach or the end of Run.
func (v *Viewer) startLoops(c *client.Client) {
	v.mu.Lock()
	if v.runCtx == nil {
		v.mu.Unlock()
		return
	}
	if v.clientCancel != nil {
		v.clientCancel()
	}
	ctx, cancel := context.WithCancel(v.runCtx)
	v.clientCancel = cancel
	v.mu.Unlock()
	go v.activityLoop(ctx, c)
	go v.frameLoop(ctx, c)
}

// Attach makes the viewer watch client c (a VDS was paired or chosen while the window is open).
// Every page that is connected gets a fresh hello, so it shows the new target.
func (v *Viewer) Attach(c *client.Client, name string) {
	c.Source = "viewer"
	v.mu.Lock()
	old := v.opt.Client
	v.opt.Client, v.opt.Name = c, name
	v.host = c.Host()
	v.resetStateLocked()
	v.mu.Unlock()
	if old != nil && old != c {
		old.Close()
	}
	v.startLoops(c)
	v.emitHello()
}

// Detach stops watching (the VDS that was watched has been removed).
func (v *Viewer) Detach() {
	v.mu.Lock()
	old := v.opt.Client
	v.opt.Client, v.opt.Name, v.host = nil, "", ""
	if v.clientCancel != nil {
		v.clientCancel()
		v.clientCancel = nil
	}
	v.resetStateLocked()
	v.mu.Unlock()
	if old != nil {
		old.Close()
	}
	v.emitHello()
}

// Watching is the profile name that is being watched ("" = none).
func (v *Viewer) Watching() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.opt.Client == nil {
		return ""
	}
	return v.opt.Name
}

func (v *Viewer) resetStateLocked() {
	v.ring, v.pending = nil, map[uint64]bool{}
	v.frame, v.meta = nil, proto.ScreenMeta{}
	v.connOK, v.connMsg, v.desktop, v.ctrl = false, "", "ready", proto.ControlState{}
	v.lastAct, v.lastChg = time.Time{}, time.Time{}
}

func (v *Viewer) emitHello() {
	v.mu.Lock()
	h := v.helloLocked()
	v.mu.Unlock()
	v.emit("hello", h)
}

func (v *Viewer) activityLoop(ctx context.Context, c *client.Client) {
	var epoch string
	var after uint64
	first := true // entries received right after (re)connecting are history, not live
	backoff := time.Second
	for ctx.Err() == nil {
		b, err := c.Activity(ctx, epoch, after, 25*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			v.setConn(false, connText(err))
			first = true
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 5*time.Second {
				backoff += time.Second
			}
			continue
		}
		backoff = time.Second
		v.setConn(true, "")
		if b.Reset || epoch != b.Epoch {
			v.mu.Lock()
			v.ring, v.pending = nil, map[uint64]bool{}
			v.mu.Unlock()
			first = true
		}
		epoch, after = b.Epoch, b.Last
		v.setControl(b.Control)
		now := time.Now().UnixMilli()
		for _, it := range b.Items {
			ra := rxActivity{Activity: it, Rx: now, Live: !first}
			v.mu.Lock()
			v.ring = append(v.ring, ra)
			if len(v.ring) > 300 {
				v.ring = append([]rxActivity(nil), v.ring[len(v.ring)-200:]...)
			}
			if ra.Live {
				v.lastAct = time.Now()
			}
			switch it.Phase {
			case "start":
				v.pending[it.ID] = true
			case "end":
				delete(v.pending, it.ID)
			}
			v.mu.Unlock()
			v.emit("activity", ra)
			if ra.Live {
				v.poke() // Claude just did something: show it without waiting for the slow idle rhythm
			}
		}
		first = false
	}
}

func connText(err error) string {
	var ae *client.APIError
	if errors.As(err, &ae) {
		if ae.Code == "unreachable" {
			return "VDS'e bağlanılamıyor"
		}
		// the mux of an agent built before the live view answers 404 for /v1/activity
		if ae.Status == http.StatusNotFound || ae.Status == http.StatusMethodNotAllowed {
			return "VDS'teki vdsagent bu pencereyi desteklemeyen eski bir sürüm: VDS'te güncel vdsagent.exe ile 'vdsagent install' çalıştırın"
		}
	}
	return err.Error()
}

func (v *Viewer) frameLoop(ctx context.Context, c *client.Client) {
	var last, agentHash string // the picture shown now; agentHash is what the agent calls it
	for ctx.Err() == nil {
		v.mu.Lock()
		active := v.watchedLocked()
		fps, q := v.fps, presets[v.quality]
		fast := time.Since(v.lastAct) < 10*time.Second || time.Since(v.lastChg) < 5*time.Second || len(v.pending) > 0
		have := ""
		if v.frame != nil {
			have = agentHash
		}
		v.mu.Unlock()
		if !active {
			v.waitFrame(ctx, time.Now(), 0, 2*time.Second)
			continue
		}
		t0 := time.Now()
		img, meta, err := c.Screenshot(ctx, proto.ScreenshotArgs{MaxEdge: q.edge, Format: "jpeg", Quality: q.quality, Cursor: false, IfHash: have})
		pace := time.Duration(float64(time.Second) / fps)
		wait := pace
		if !fast {
			wait = 1500 * time.Millisecond
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			switch {
			case client.IsCode(err, "no_session"):
				v.setDesktop("none")
				wait = 3 * time.Second
			case client.IsCode(err, "paused"):
				v.setDesktop("blocked") // an older agent without the viewer exemption
				wait = 3 * time.Second
			default:
				v.setConn(false, connText(err))
				wait = 3 * time.Second
			}
			sleepCtx(ctx, wait)
			continue
		}
		v.setConn(true, "")
		v.setDesktop("ready")
		changed := !meta.Unchanged
		if changed {
			agentHash = meta.Hash
			sum := agentHash
			if sum == "" { // an older agent always sends the image: compare here
				h := fnv.New64a()
				_, _ = h.Write(img)
				sum = "fnv " + strconv.FormatUint(h.Sum64(), 16)
			}
			changed, last = sum != last, sum
		}
		meta.Hash, meta.Unchanged = "", false // of no interest to the page or a recording
		v.mu.Lock()
		cursorMoved := meta.CursorX != v.meta.CursorX || meta.CursorY != v.meta.CursorY
		geom := meta.Width != v.meta.Width || meta.Height != v.meta.Height || meta.Left != v.meta.Left || meta.Top != v.meta.Top || meta.Scale != v.meta.Scale
		if img != nil && (changed || v.frame == nil) {
			v.frame, v.frameMIME = img, meta.Mime
			v.frameID++
			v.lastChg = time.Now()
			memx.Touch()
		}
		v.meta = meta
		fm := frameMsg{N: v.frameID, Meta: meta, Changed: changed}
		rec := v.rec
		v.mu.Unlock()
		if changed || cursorMoved || geom {
			v.emit("frame", fm)
		}
		if changed && rec != nil {
			rec.frame(fm.N, img, meta)
			if st := rec.status(); st.Note != "" || !st.On {
				v.stopRecording()
			}
		}
		v.waitFrame(ctx, t0, pace, wait)
	}
}

// waitFrame waits until `wait` after t0, or until poke is called but not before `pace` after t0.
func (v *Viewer) waitFrame(ctx context.Context, t0 time.Time, pace, wait time.Duration) {
	t := time.NewTimer(time.Until(t0.Add(wait)))
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	case <-v.wake:
		sleepCtx(ctx, time.Until(t0.Add(pace)))
	}
}

func (v *Viewer) setDesktop(s string) {
	v.mu.Lock()
	changed := v.desktop != s
	v.desktop = s
	v.mu.Unlock()
	if changed {
		v.emit("desktop", map[string]string{"state": s})
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// ---- recording control ----

func (v *Viewer) startRecording() (recMsg, error) {
	v.mu.Lock()
	if v.rec != nil {
		st := v.rec.status()
		v.mu.Unlock()
		return st, nil
	}
	v.mu.Unlock()
	base := v.opt.RecordDir
	if base == "" {
		base = defaultRecordDir()
	}
	r, err := newRecorder(base, v.opt.Name, v.host, v.opt.RecordCap)
	if err != nil {
		return recMsg{}, err
	}
	v.mu.Lock()
	v.rec = r
	h := v.helloLocked()
	v.mu.Unlock()
	// the recording starts with the current state, so a replay is complete on its own
	r.event("conn", connMsg{OK: h.Conn.OK, Msg: h.Conn.Msg})
	r.event("control", h.Control)
	r.event("desktop", map[string]string{"state": h.Desktop})
	v.mu.Lock()
	if v.frame != nil {
		r.frame(v.frameID, v.frame, v.meta)
	}
	v.mu.Unlock()
	st := r.status()
	v.emit("rec", st)
	v.log.Printf("kayıt başladı: %s", st.Dir)
	return st, nil
}

func (v *Viewer) stopRecording() {
	v.mu.Lock()
	r := v.rec
	v.rec = nil
	v.mu.Unlock()
	if r == nil {
		return
	}
	st := r.close()
	v.emit("rec", st)
	v.log.Printf("kayıt bitti: %s (%d kare, %s)", st.Dir, st.Frames, humanBytes(st.Bytes))
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

// ---- HTTP ----

func (v *Viewer) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	static := http.FileServer(http.FS(sub))
	mux.HandleFunc("/", v.guard(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/app.js", "/app.css", "/favicon.svg":
		case "/setup", "/setup.js", "/setup.css":
			if v.opt.Panel == nil {
				http.NotFound(w, r)
				return
			}
			if r.URL.Path == "/setup" { // the file server would redirect "/setup.html"; serve it under the clean name
				r.URL.Path = "/setup.html"
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		static.ServeHTTP(w, r)
	}))
	if v.opt.Panel != nil {
		mux.HandleFunc("GET /api/panel/state", v.guard(v.handlePanelState))
		mux.HandleFunc("GET /api/panel/events", v.guard(v.handlePanelEvents))
		mux.HandleFunc("POST /api/panel/{op}", v.guard(v.handlePanelOp))
	}
	mux.HandleFunc("GET /api/events", v.guard(v.handleEvents))
	mux.HandleFunc("GET /api/frame", v.guard(v.handleFrame))
	mux.HandleFunc("POST /api/pause", v.guard(v.handlePause))
	mux.HandleFunc("POST /api/record", v.guard(v.handleRecord))
	mux.HandleFunc("POST /api/settings", v.guard(v.handleSettings))
	mux.HandleFunc("POST /api/visible", v.guard(v.handleVisible))
	mux.HandleFunc("GET /api/replay/events", v.guard(v.handleReplayEvents))
	mux.HandleFunc("GET /api/replay/frame", v.guard(v.handleReplayFrame))
	return mux
}

func (v *Viewer) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		// DNS-rebinding defence: only our own loopback names are served
		if !v.hosts[strings.ToLower(r.Host)] {
			http.Error(w, "geçersiz Host", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.Query().Get("t") != "" {
			if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("t")), []byte(v.token)) != 1 {
				http.Error(w, "geçersiz anahtar", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: v.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			to := "/"
			if r.URL.Query().Get("p") == "setup" && v.opt.Panel != nil {
				to = "/setup"
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		ck, err := r.Cookie(cookieName)
		if err != nil || subtle.ConstantTimeCompare([]byte(ck.Value), []byte(v.token)) != 1 {
			http.Error(w, "oturum anahtarı yok: bu sayfayı VdsBridge uygulamasından açın", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("X-Viewer") != "1" {
				http.Error(w, "geçersiz istek kaynağı", http.StatusForbidden)
				return
			}
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (v *Viewer) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "akış desteklenmiyor", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	ch := make(chan []byte, 512)
	v.mu.Lock()
	v.nextPage++
	hm := v.helloLocked()
	hm.Page = v.nextPage
	hello, _ := json.Marshal(hm)
	v.subs[ch] = &pageConn{id: hm.Page}
	v.mu.Unlock()
	v.poke()
	defer func() {
		v.mu.Lock()
		if _, ok := v.subs[ch]; ok {
			delete(v.subs, ch)
			close(ch)
		}
		v.mu.Unlock()
	}()
	fmt.Fprintf(w, "retry: 1500\nevent: hello\ndata: %s\n\n", hello)
	fl.Flush()
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if _, err := w.Write(msg); err != nil {
				return
			}
			fl.Flush()
		case <-beat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

func (v *Viewer) handleFrame(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	img, mime := v.frame, v.frameMIME
	v.mu.Unlock()
	if img == nil {
		http.Error(w, "henüz görüntü yok", http.StatusNotFound)
		return
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(img)))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(img)
}

// handleVisible lets a page say that it is hidden (minimised, covered) or shown again. While nobody
// can see the screen and nothing is recorded, the VDS is not asked for images at all.
func (v *Viewer) handleVisible(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Page   uint64 `json:"page"`
		Hidden bool   `json:"hidden"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		http.Error(w, "geçersiz JSON", http.StatusBadRequest)
		return
	}
	v.mu.Lock()
	for _, p := range v.subs {
		if p.id == req.Page {
			p.hidden = req.Hidden
		}
	}
	v.mu.Unlock()
	if !req.Hidden {
		v.poke()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (v *Viewer) handlePause(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	c := v.opt.Client
	v.mu.Unlock()
	if c == nil {
		http.Error(w, "VDS'e bağlı değil (oynatma kipi ya da henüz eşleşme yok)", http.StatusConflict)
		return
	}
	var req proto.ControlRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "geçersiz JSON", http.StatusBadRequest)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if req.Paused && reason == "" {
		reason = "görüntüleyiciden durduruldu"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	st, err := c.SetPaused(ctx, req.Paused, reason)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	v.setControl(st)
	writeJSON(w, http.StatusOK, st)
}

func (v *Viewer) handleRecord(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		http.Error(w, "geçersiz JSON", http.StatusBadRequest)
		return
	}
	if v.opt.ReplayDir != "" {
		http.Error(w, "oynatma kipinde kayıt yapılmaz", http.StatusConflict)
		return
	}
	if v.Watching() == "" {
		http.Error(w, "kayıt için önce bir VDS ile eşleşin", http.StatusConflict)
		return
	}
	if !req.On {
		v.stopRecording()
		writeJSON(w, http.StatusOK, recMsg{})
		return
	}
	st, err := v.startRecording()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (v *Viewer) handleSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FPS     float64 `json:"fps"`
		Quality string  `json:"quality"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		http.Error(w, "geçersiz JSON", http.StatusBadRequest)
		return
	}
	v.mu.Lock()
	if req.FPS >= 0.5 && req.FPS <= 10 {
		v.fps = req.FPS
	}
	if _, ok := presets[req.Quality]; ok {
		v.quality = req.Quality
	}
	out := map[string]any{"fps": v.fps, "quality": v.quality}
	v.mu.Unlock()
	v.emit("settings", out)
	v.poke()
	writeJSON(w, http.StatusOK, out)
}
