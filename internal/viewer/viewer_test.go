package viewer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/ops"
	"vdsbridge/internal/agent/shot"
	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
)

// ---- a real agent with a scripted desktop ----

type fakeBackend struct {
	*ops.Local
	mu    sync.Mutex
	px    uint8 // changes with every input so that screenshots differ
	curX  int
	curY  int
	ready bool

	modern bool // answers IfHash like a current agent; otherwise it behaves like an older one
	asked  int  // screenshot calls
	sent   int  // of these, answered with an image
}

func (f *fakeBackend) counts() (asked, sent int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked, f.sent
}

func (f *fakeBackend) Ensure(context.Context, time.Duration) error { return nil }
func (f *fakeBackend) Status() proto.HelperStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready {
		return proto.HelperStatus{Mode: "none", Detail: "oturum yok"}
	}
	return proto.HelperStatus{Mode: "helper", Ready: true, Session: 2, User: `VDS\admin`}
}
func (f *fakeBackend) setReady(v bool) { f.mu.Lock(); f.ready = v; f.mu.Unlock() }

func (f *fakeBackend) Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error) {
	switch op {
	case "screenshot":
		f.mu.Lock()
		px, cx, cy, modern := f.px, f.curX, f.curY, f.modern
		f.asked++
		f.mu.Unlock()
		im := image.NewRGBA(image.Rect(0, 0, 64, 36))
		for y := 0; y < 36; y++ {
			for x := 0; x < 64; x++ {
				im.Set(x, y, color.RGBA{px, uint8(x * 4), uint8(y * 7), 255})
			}
		}
		m := proto.ScreenMeta{Width: 64, Height: 36, OrigWidth: 640, OrigHeight: 360, Scale: 0.1, CursorX: cx, CursorY: cy, Mime: "image/jpeg"}
		if modern {
			data, err := shot.Encode(args.(proto.ScreenshotArgs), &m, im)
			if !m.Unchanged {
				f.mu.Lock()
				f.sent++
				f.mu.Unlock()
			}
			raw, _ := json.Marshal(m)
			return raw, data, err
		}
		var b bytes.Buffer
		_ = jpeg.Encode(&b, im, nil)
		raw, _ := json.Marshal(m)
		return raw, b.Bytes(), nil
	case "input":
		raw, _ := json.Marshal(args)
		var r proto.InputRequest
		_ = json.Unmarshal(raw, &r)
		f.mu.Lock()
		for _, a := range r.Actions {
			f.px += 40
			if a.Type == "click" || a.Type == "move" {
				f.curX, f.curY = a.X, a.Y
			}
		}
		f.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil, nil
	}
	return f.Local.Call(ctx, op, args, data)
}

type fakeSess struct{ b *fakeBackend }

func (s fakeSess) Status() proto.SessionStatus { return proto.SessionStatus{Helper: s.b.Status()} }
func (s fakeSess) AttachConsole() error        { return nil }

type env struct {
	st    *client.Store
	be    *fakeBackend
	home  string
	agent *agent.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	storeDir := t.TempDir()
	t.Setenv("VDSBRIDGE_CLIENT_HOME", storeDir)
	be := &fakeBackend{Local: &ops.Local{D: ops.New(t.TempDir(), 0)}, ready: true}
	home := t.TempDir()
	srv, err := agent.NewServer(agent.Options{Home: home, Backend: be, Sess: fakeSess{be}, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sctx, scancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.ServeListener(sctx, ln); close(done) }()
	t.Cleanup(func() { scancel(); <-done; srv.Close() })
	_, b, err := agent.MakePairBundle(home, 5*time.Minute, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	b.Port = ln.Addr().(*net.TCPAddr).Port
	ps, err := proto.EncodePair(b)
	if err != nil {
		t.Fatal(err)
	}
	st := client.OpenStore(storeDir)
	if _, err := client.Pair(context.Background(), st, ps, "t", "", true); err != nil {
		t.Fatalf("pair: %v", err)
	}
	return &env{st: st, be: be, home: home, agent: srv}
}

func (e *env) client(t *testing.T, source string) *client.Client {
	t.Helper()
	c, err := e.st.Open("t")
	if err != nil {
		t.Fatal(err)
	}
	c.Source = source
	t.Cleanup(c.Close)
	return c
}

// ---- a running viewer and a browser-like client ----

type page struct {
	t    *testing.T
	v    *Viewer
	base string
	hc   *http.Client
}

func startViewer(t *testing.T, opt Options) *page {
	t.Helper()
	opt.Log = log.New(io.Discard, "", 0)
	v, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := v.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = v.Run(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &page{t: t, v: v, base: "http://" + ln.Addr().String(), hc: hc}
}

// login opens the one-time URL like the app window does and keeps the cookie.
func (p *page) login() {
	p.t.Helper()
	resp, err := p.hc.Get(p.v.URL())
	if err != nil {
		p.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		p.t.Fatalf("token URL: want 303, got %d", resp.StatusCode)
	}
}

func (p *page) post(path string, body string, headers map[string]string) (int, string) {
	p.t.Helper()
	req, _ := http.NewRequest("POST", p.base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (p *page) okPost(path, body string) string {
	p.t.Helper()
	code, out := p.post(path, body, map[string]string{"Origin": p.base, "X-Viewer": "1"})
	if code != 200 {
		p.t.Fatalf("POST %s: %d %s", path, code, out)
	}
	return out
}

type sseEvent struct {
	Name string
	Data json.RawMessage
}

// events opens /api/events and delivers parsed events on a channel until the test ends.
func (p *page) events() <-chan sseEvent {
	p.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	p.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", p.base+"/api/events", nil)
	resp, err := p.hc.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		p.t.Fatalf("/api/events: %d", resp.StatusCode)
	}
	ch := make(chan sseEvent, 256)
	go func() {
		defer resp.Body.Close()
		defer close(ch)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 8<<20)
		var name string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				select {
				case ch <- sseEvent{name, json.RawMessage(strings.TrimPrefix(line, "data: "))}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return ch
}

// expect waits for an event named name for which ok returns true.
func expect(t *testing.T, ch <-chan sseEvent, name string, ok func(json.RawMessage) bool) json.RawMessage {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case e, open := <-ch:
			if !open {
				t.Fatalf("event stream closed while waiting for %q", name)
			}
			if e.Name == name && (ok == nil || ok(e.Data)) {
				return e.Data
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q event", name)
		}
	}
}

func isAct(kind, phase string) func(json.RawMessage) bool {
	return func(d json.RawMessage) bool {
		var a rxActivity
		return json.Unmarshal(d, &a) == nil && a.Kind == kind && a.Phase == phase && a.Live
	}
}

// ---- tests ----

func TestGuard(t *testing.T) {
	dir := t.TempDir()
	p := startViewer(t, Options{ReplayDir: dir})

	get := func(path string, host string, cookie bool) *http.Response {
		req, _ := http.NewRequest("GET", p.base+path, nil)
		if host != "" {
			req.Host = host
		}
		if cookie {
			u, _ := url.Parse(p.base)
			for _, c := range p.hc.Jar.Cookies(u) {
				req.AddCookie(c)
			}
		}
		resp, err := p.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	if r := get("/", "", false); r.StatusCode != 401 {
		t.Errorf("no cookie: want 401, got %d", r.StatusCode)
	}
	if r := get("/api/events", "", false); r.StatusCode != 401 {
		t.Errorf("events without cookie: want 401, got %d", r.StatusCode)
	}
	if r := get("/?t=wrong", "", false); r.StatusCode != 403 {
		t.Errorf("wrong token: want 403, got %d", r.StatusCode)
	}
	p.login()
	u, _ := url.Parse(p.base)
	var ck *http.Cookie
	for _, c := range p.hc.Jar.Cookies(u) {
		if c.Name == cookieName {
			ck = c
		}
	}
	if ck == nil || ck.Value != p.v.Token() {
		t.Fatal("login did not set the session cookie")
	}
	resp, err := http.Get(p.base + "/?t=" + p.v.Token())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, c := range resp.Request.Response.Cookies() {
		if c.Name == cookieName && (!c.HttpOnly || c.SameSite != http.SameSiteStrictMode) {
			t.Errorf("cookie must be HttpOnly and SameSite=Strict: %+v", c)
		}
	}
	r := get("/", "", true)
	if r.StatusCode != 200 {
		t.Errorf("with cookie: want 200, got %d", r.StatusCode)
	}
	csp := r.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe-inline") {
		t.Errorf("CSP too loose: %q", csp)
	}
	for _, path := range []string{"/app.js", "/app.css", "/favicon.svg"} {
		if r := get(path, "", true); r.StatusCode != 200 {
			t.Errorf("%s: want 200, got %d", path, r.StatusCode)
		}
	}
	for _, path := range []string{"/index.html", "/web/app.js", "/viewer.go", "/../etc"} {
		if r := get(path, "", true); r.StatusCode == 200 {
			t.Errorf("%s must not be served", path)
		}
	}
	// DNS rebinding: a foreign Host header is refused even with the cookie
	if r := get("/", "evil.example:80", true); r.StatusCode != 403 {
		t.Errorf("foreign Host: want 403, got %d", r.StatusCode)
	}
	// state-changing calls need the page's Origin and header
	if code, _ := p.post("/api/settings", `{"fps":2}`, nil); code != 403 {
		t.Errorf("POST without Origin/X-Viewer: want 403, got %d", code)
	}
	if code, _ := p.post("/api/settings", `{"fps":2}`, map[string]string{"Origin": "http://evil.example", "X-Viewer": "1"}); code != 403 {
		t.Errorf("POST with foreign Origin: want 403, got %d", code)
	}
	if code, _ := p.post("/api/settings", `{"fps":2}`, map[string]string{"Origin": p.base}); code != 403 {
		t.Errorf("POST without X-Viewer: want 403, got %d", code)
	}
	if out := p.okPost("/api/settings", `{"fps":2,"quality":"low"}`); !strings.Contains(out, `"quality":"low"`) {
		t.Errorf("settings: %s", out)
	}
}

func TestLiveActivityFrameAndPause(t *testing.T) {
	e := newEnv(t)
	p := startViewer(t, Options{Client: e.client(t, "viewer"), Name: "t", FPS: 10})
	p.login()
	ch := p.events()

	var hello helloMsg
	if err := json.Unmarshal(expect(t, ch, "hello", nil), &hello); err != nil {
		t.Fatal(err)
	}
	if hello.Mode != "live" || hello.Name != "t" {
		t.Fatalf("hello: %+v", hello)
	}
	expect(t, ch, "conn", func(d json.RawMessage) bool { return strings.Contains(string(d), `"ok":true`) })

	// the first frame arrives and the frame endpoint serves it
	expect(t, ch, "frame", nil)
	resp, err := p.hc.Get(p.base + "/api/frame")
	if err != nil {
		t.Fatal(err)
	}
	img, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.HasPrefix(img, []byte{0xff, 0xd8}) {
		t.Fatalf("/api/frame: %d, %d bytes", resp.StatusCode, len(img))
	}

	// what an agent (source mcp) does shows up as start+end with the actions
	mcpc := e.client(t, "mcp")
	if _, err := mcpc.Input(context.Background(), []proto.InputAction{{Type: "click", X: 320, Y: 180}}); err != nil {
		t.Fatal(err)
	}
	var start rxActivity
	if err := json.Unmarshal(expect(t, ch, "activity", isAct("input", "start")), &start); err != nil {
		t.Fatal(err)
	}
	if start.Source != "mcp" || len(start.Actions) != 1 || start.Actions[0].X != 320 {
		t.Fatalf("start entry: %+v", start)
	}
	expect(t, ch, "activity", isAct("input", "end"))
	// the screen changed because of the click: a frame event with the new cursor position
	expect(t, ch, "frame", func(d json.RawMessage) bool {
		var f frameMsg
		return json.Unmarshal(d, &f) == nil && f.Meta.CursorX == 320 && f.Meta.CursorY == 180
	})

	// the viewer's own polling never shows up as activity or in the audit log
	if n := countAudit(t, e.home, `"source":"viewer"`); n != 0 {
		t.Errorf("viewer reads must not be audited, found %d entries", n)
	}

	// Stop button: pauses the agent, an agent's next call gets 423 "paused"
	p.okPost("/api/pause", `{"paused":true,"reason":"deneme"}`)
	expect(t, ch, "control", func(d json.RawMessage) bool { return strings.Contains(string(d), `"paused":true`) })
	_, err = mcpc.Input(context.Background(), []proto.InputAction{{Type: "click", X: 1, Y: 1}})
	if !client.IsCode(err, "paused") {
		t.Fatalf("paused agent must answer code paused, got %v", err)
	}
	// ... while the viewer itself keeps seeing the screen
	e.be.mu.Lock()
	e.be.px += 90
	e.be.mu.Unlock()
	expect(t, ch, "frame", func(d json.RawMessage) bool { var f frameMsg; return json.Unmarshal(d, &f) == nil && f.Changed })
	p.okPost("/api/pause", `{"paused":false}`)
	expect(t, ch, "control", func(d json.RawMessage) bool { return strings.Contains(string(d), `"paused":false`) })
	if _, err := mcpc.Input(context.Background(), []proto.InputAction{{Type: "move", X: 2, Y: 2}}); err != nil {
		t.Fatalf("after resume: %v", err)
	}

	// no desktop session: the viewer reports it instead of failing
	e.be.setReady(false)
	expect(t, ch, "desktop", func(d json.RawMessage) bool { return strings.Contains(string(d), `none`) })
}

func countAudit(t *testing.T, home, needle string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, "logs", "audit.log"))
	if err != nil {
		return 0
	}
	return strings.Count(string(b), needle)
}

func TestRecordingRedactsTypedTextAndReplays(t *testing.T) {
	e := newEnv(t)
	recBase := t.TempDir()
	p := startViewer(t, Options{Client: e.client(t, "viewer"), Name: "kayıt/deneme", FPS: 10, RecordDir: recBase})
	p.login()
	ch := p.events()
	expect(t, ch, "hello", nil)
	expect(t, ch, "frame", nil)

	var st recMsg
	if err := json.Unmarshal([]byte(p.okPost("/api/record", `{"on":true}`)), &st); err != nil || !st.On || st.Dir == "" {
		t.Fatalf("record start: %+v %v", st, err)
	}
	if !strings.HasPrefix(st.Dir, recBase) || strings.ContainsAny(filepath.Base(st.Dir), `/\:`) {
		t.Fatalf("unsafe recording folder %q", st.Dir)
	}

	mcpc := e.client(t, "mcp")
	secret := "sirrim-olan-parola-123"
	if _, err := mcpc.Input(context.Background(), []proto.InputAction{{Type: "click", X: 100, Y: 100}, {Type: "text", Text: secret}}); err != nil {
		t.Fatal(err)
	}
	expect(t, ch, "activity", isAct("input", "end"))
	expect(t, ch, "frame", func(d json.RawMessage) bool { var f frameMsg; return json.Unmarshal(d, &f) == nil && f.Changed })
	time.Sleep(1200 * time.Millisecond) // frames are stored at most once a second
	if _, err := mcpc.Input(context.Background(), []proto.InputAction{{Type: "click", X: 200, Y: 100}}); err != nil {
		t.Fatal(err)
	}
	expect(t, ch, "activity", isAct("input", "end"))
	p.okPost("/api/record", `{"on":false}`)

	ev, err := os.ReadFile(filepath.Join(st.Dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ev), secret) {
		t.Fatal("typed text leaked into the recording")
	}
	if !strings.Contains(string(ev), "[22 karakter]") {
		t.Fatalf("typed text should be replaced by its length; events:\n%s", ev)
	}
	frames, _ := filepath.Glob(filepath.Join(st.Dir, "frames", "*.jpg"))
	if len(frames) == 0 {
		t.Fatal("no frame images were stored")
	}
	if fi, err := os.Stat(filepath.Join(st.Dir, "events.jsonl")); err != nil || fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("recording files must be private: %v %v", fi, err)
	}

	// replay the same folder in a second viewer (no VDS involved)
	rp := startViewer(t, Options{ReplayDir: st.Dir, Name: "r"})
	rp.login()
	resp, err := rp.hc.Get(rp.base + "/api/replay/events")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Session map[string]any `json:"session"`
		Events  []struct {
			T int64           `json:"t"`
			K string          `json:"k"`
			V json.RawMessage `json:"v"`
		} `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(data.Events) < 4 || data.Session["profile"] != "kayıt/deneme" {
		t.Fatalf("replay events: %d, session %v", len(data.Events), data.Session)
	}
	for i := 1; i < len(data.Events); i++ {
		if data.Events[i].T < data.Events[i-1].T {
			t.Fatal("events are not in time order")
		}
	}
	var n int
	for _, ev := range data.Events {
		if ev.K == "frame" {
			var f frameMsg
			_ = json.Unmarshal(ev.V, &f)
			n = int(f.N)
			break
		}
	}
	fr, err := rp.hc.Get(rp.base + "/api/replay/frame?n=" + strconv.Itoa(n))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(fr.Body)
	fr.Body.Close()
	if fr.StatusCode != 200 || !bytes.HasPrefix(b, []byte{0xff, 0xd8}) {
		t.Fatalf("replay frame %d: %d", n, fr.StatusCode)
	}
	for _, bad := range []string{"../session.json", "1/../../x", "abc", "-1"} {
		r, err := rp.hc.Get(rp.base + "/api/replay/frame?n=" + url.QueryEscape(bad))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode == 200 {
			t.Errorf("frame n=%q must be refused", bad)
		}
	}
	// a replay viewer is not connected to any VDS: it cannot pause or record
	if code, _ := rp.post("/api/pause", `{"paused":true}`, map[string]string{"Origin": rp.base, "X-Viewer": "1"}); code != http.StatusConflict {
		t.Errorf("pause in replay mode: want 409, got %d", code)
	}
	// and the live viewer's replay endpoints are off
	lr, err := p.hc.Get(p.base + "/api/replay/events")
	if err != nil {
		t.Fatal(err)
	}
	lr.Body.Close()
	if lr.StatusCode != 404 {
		t.Errorf("replay endpoint on a live viewer: want 404, got %d", lr.StatusCode)
	}
}

func TestRedactOnlyTouchesText(t *testing.T) {
	a := rxActivity{Activity: proto.Activity{Kind: "input", Summary: "input click,text", Actions: []proto.InputAction{
		{Type: "click", X: 5, Y: 6}, {Type: "text", Text: "öğrenci şifresi"}}}}
	out := redact(a).(rxActivity)
	if out.Actions[1].Text != "[15 karakter]" || out.Actions[0].X != 5 {
		t.Fatalf("redact: %+v", out.Actions)
	}
	if a.Actions[1].Text != "öğrenci şifresi" {
		t.Fatal("redact must not modify its input")
	}
	raw, _ := json.Marshal(a)
	if s, _ := json.Marshal(redact(json.RawMessage(raw))); strings.Contains(string(s), "şifresi") {
		t.Fatalf("raw payload not redacted: %s", s)
	}
}

func TestIdleExitAfterWindowCloses(t *testing.T) {
	e := newEnv(t)
	idle := make(chan struct{}, 1)
	p := startViewer(t, Options{Client: e.client(t, "viewer"), Name: "t", FPS: 10,
		IdleExit: 600 * time.Millisecond, StartGrace: 30 * time.Second, OnIdle: func() { idle <- struct{}{} }})
	p.login()

	ctx, closeWindow := context.WithCancel(context.Background())
	defer closeWindow()
	req, _ := http.NewRequestWithContext(ctx, "GET", p.base+"/api/events", nil)
	resp, err := p.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case <-idle:
		t.Fatal("OnIdle fired while the window was still connected")
	case <-time.After(1500 * time.Millisecond):
	}
	closeWindow() // the user closes the app window: its event stream drops
	select {
	case <-idle:
	case <-time.After(6 * time.Second):
		t.Fatal("OnIdle did not fire after the window closed")
	}
}

func TestIdleExitWhenWindowNeverConnects(t *testing.T) {
	e := newEnv(t)
	idle := make(chan struct{}, 1)
	startViewer(t, Options{Client: e.client(t, "viewer"), Name: "t", FPS: 10,
		IdleExit: time.Second, StartGrace: 800 * time.Millisecond, OnIdle: func() { idle <- struct{}{} }})
	select {
	case <-idle:
	case <-time.After(6 * time.Second):
		t.Fatal("OnIdle did not fire although no window ever connected")
	}
}

// A screen that does not change is still checked, but its image travels only once. The cursor is
// reported all the same, and a real change arrives as a new frame.
func TestStillScreenIsSentOnce(t *testing.T) {
	e := newEnv(t)
	e.be.modern = true
	p := startViewer(t, Options{Client: e.client(t, "viewer"), Name: "t", FPS: 10})
	p.login()
	ev := p.events()
	expect(t, ev, "frame", func(d json.RawMessage) bool { return strings.Contains(string(d), `"changed":true`) })
	waitFor(t, "birkaç kare denetimi", func() bool { a, _ := e.be.counts(); return a >= 5 })
	if a, s := e.be.counts(); s != 1 {
		t.Fatalf("%d denetimde %d görüntü gönderildi, 1 bekleniyordu", a, s)
	}
	e.be.mu.Lock()
	e.be.curX, e.be.curY = 33, 44
	e.be.mu.Unlock()
	d := expect(t, ev, "frame", func(d json.RawMessage) bool { return strings.Contains(string(d), `"cursor_x":33`) })
	if strings.Contains(string(d), `"changed":true`) || strings.Contains(string(d), "hash") {
		t.Fatalf("yalnızca imleç oynadı: %s", d)
	}
	resp, err := p.hc.Get(p.base + "/api/frame?n=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if im, err := jpeg.Decode(resp.Body); err != nil || im.Bounds().Dx() != 64 {
		t.Fatalf("değişmeyen ekranın görüntüsü kayboldu: %v", err)
	}
	e.be.mu.Lock()
	e.be.px += 40
	e.be.mu.Unlock()
	expect(t, ev, "frame", func(d json.RawMessage) bool { return strings.Contains(string(d), `"changed":true`) })
}

// While the window is minimised the VDS is not asked for its screen; showing it again refreshes at
// once. A recording needs the screen even then.
func TestHiddenWindowStopsScreenRequests(t *testing.T) {
	e := newEnv(t)
	e.be.modern = true
	p := startViewer(t, Options{Client: e.client(t, "viewer"), Name: "t", FPS: 10, RecordDir: t.TempDir()})
	p.login()
	ev := p.events()
	var hello struct {
		Page uint64 `json:"page"`
	}
	_ = json.Unmarshal(expect(t, ev, "hello", func(json.RawMessage) bool { return true }), &hello)
	if hello.Page == 0 {
		t.Fatal("sayfa kimliği yok")
	}
	expect(t, ev, "frame", func(json.RawMessage) bool { return true })
	vis := func(h bool) { p.okPost("/api/visible", fmt.Sprintf(`{"page":%d,"hidden":%v}`, hello.Page, h)) }
	vis(true)
	time.Sleep(400 * time.Millisecond) // a request may have been on its way
	a0, _ := e.be.counts()
	time.Sleep(1200 * time.Millisecond)
	if a, _ := e.be.counts(); a != a0 {
		t.Fatalf("gizli pencere için %d ekran istendi", a-a0)
	}
	p.okPost("/api/record", `{"on":true}`)
	waitFor(t, "kayıt sürerken ekran", func() bool { a, _ := e.be.counts(); return a > a0+2 })
	p.okPost("/api/record", `{"on":false}`)
	time.Sleep(400 * time.Millisecond)
	e.be.mu.Lock()
	e.be.px += 40
	e.be.mu.Unlock()
	t0 := time.Now()
	vis(false)
	expect(t, ev, "frame", func(d json.RawMessage) bool { return strings.Contains(string(d), `"changed":true`) })
	if d := time.Since(t0); d > 1500*time.Millisecond {
		t.Fatalf("yeniden görünen pencere %v sonra tazelendi", d)
	}
	if code, _ := p.post("/api/visible", `{"page":1,"hidden":true}`, nil); code != http.StatusForbidden {
		t.Fatalf("korumasız istek kabul edildi: %d", code)
	}
}

// After a quiet spell the screen is looked at only every 1.5 s; the first action must not wait for that.
func TestActivityWakesTheScreenLoop(t *testing.T) {
	e := newEnv(t)
	e.be.modern = true
	p := startViewer(t, Options{Client: e.client(t, "viewer"), Name: "t", FPS: 10})
	p.login()
	ev := p.events()
	expect(t, ev, "frame", func(json.RawMessage) bool { return true })
	time.Sleep(300 * time.Millisecond)
	p.v.mu.Lock()
	p.v.lastChg, p.v.lastAct = time.Time{}, time.Time{} // as if nothing had happened for long
	p.v.mu.Unlock()
	a0, _ := e.be.counts()
	waitFor(t, "yavaş ritim", func() bool { a, _ := e.be.counts(); return a > a0 })
	time.Sleep(150 * time.Millisecond) // now inside a 1.5 s wait
	t0 := time.Now()
	if _, err := e.client(t, "mcp").Input(context.Background(), []proto.InputAction{{Type: "click", X: 5, Y: 6}}); err != nil {
		t.Fatal(err)
	}
	expect(t, ev, "frame", func(d json.RawMessage) bool { return strings.Contains(string(d), `"changed":true`) })
	if d := time.Since(t0); d > 1100*time.Millisecond {
		t.Fatalf("işlem %v sonra göründü", d)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("olmadı: %s", what)
}
