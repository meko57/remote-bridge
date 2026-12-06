package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/ops"
	"vdsbridge/internal/client"
	"vdsbridge/internal/mcp"
	"vdsbridge/internal/proto"
)

// ---- fake desktop backend: real exec/jobs, scripted screen/mouse/keyboard ----

type fakeBackend struct {
	*ops.Local
	mu      sync.Mutex
	ready   bool
	actions []proto.InputAction
	shots   []proto.ScreenshotArgs
	clip    string
	winActs []proto.WindowActionRequest
	attach  int
}

func newFakeBackend(t *testing.T, ready bool) *fakeBackend {
	d := ops.New(t.TempDir(), 0)
	return &fakeBackend{Local: &ops.Local{D: d}, ready: ready}
}

func (f *fakeBackend) setReady(v bool) { f.mu.Lock(); f.ready = v; f.mu.Unlock() }
func (f *fakeBackend) isReady() bool   { f.mu.Lock(); defer f.mu.Unlock(); return f.ready }

func (f *fakeBackend) Ensure(context.Context, time.Duration) error {
	if f.isReady() {
		return nil
	}
	return &proto.OpError{Status: 503, Msg: "masaüstü oturumu yok"}
}

func (f *fakeBackend) Status() proto.HelperStatus {
	if f.isReady() {
		return proto.HelperStatus{Mode: "helper", Ready: true, Session: 2, User: `VDS\admin`, Elevated: true}
	}
	return proto.HelperStatus{Mode: "none", Detail: "oturum yok"}
}

func decode(args any, v any) {
	b, _ := json.Marshal(args)
	_ = json.Unmarshal(b, v)
}

func tinyPNG() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 8, 4)))
	return b.Bytes()
}

func (f *fakeBackend) Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error) {
	switch op {
	case "screenshot":
		var a proto.ScreenshotArgs
		decode(args, &a)
		f.mu.Lock()
		f.shots = append(f.shots, a)
		f.mu.Unlock()
		m := proto.ScreenMeta{Width: 1600, Height: 900, OrigWidth: 3200, OrigHeight: 1800, Scale: 0.5, CursorX: 400, CursorY: 200, Mime: "image/png", Desktop: "Default"}
		if len(a.Region) == 4 {
			m = proto.ScreenMeta{Width: a.Region[2], Height: a.Region[3], OrigWidth: a.Region[2], OrigHeight: a.Region[3], Scale: 1,
				Left: a.Region[0], Top: a.Region[1], CursorX: a.Region[0], CursorY: a.Region[1], Mime: "image/png"}
		}
		raw, _ := json.Marshal(m)
		return raw, tinyPNG(), nil
	case "input":
		var r proto.InputRequest
		decode(args, &r)
		f.mu.Lock()
		f.actions = append(f.actions, r.Actions...)
		f.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil, nil
	case "windows":
		raw, _ := json.Marshal([]proto.WindowInfo{{HWND: 4242, Title: "Notepad", PID: 77, X: 1, Y: 2, W: 300, H: 200, Foreground: true}})
		return raw, nil, nil
	case "window_action":
		var r proto.WindowActionRequest
		decode(args, &r)
		f.mu.Lock()
		f.winActs = append(f.winActs, r)
		f.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil, nil
	case "clipboard_get":
		f.mu.Lock()
		defer f.mu.Unlock()
		raw, _ := json.Marshal(proto.ClipboardRequest{Text: f.clip})
		return raw, nil, nil
	case "clipboard_set":
		var r proto.ClipboardRequest
		decode(args, &r)
		f.mu.Lock()
		f.clip = r.Text
		f.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil, nil
	}
	return f.Local.Call(ctx, op, args, data)
}

func (f *fakeBackend) lastAction(t *testing.T) proto.InputAction {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.actions) == 0 {
		t.Fatal("no input action reached the backend")
	}
	return f.actions[len(f.actions)-1]
}

type fakeSess struct {
	b         *fakeBackend
	attachErr error
	station   string
}

func (s *fakeSess) Status() proto.SessionStatus {
	st := "disconnected"
	if s.b.isReady() {
		st = "active"
	}
	station := s.station
	if station == "" {
		station = "Console"
	}
	return proto.SessionStatus{Helper: s.b.Status(), Console: 2,
		Sessions: []proto.SessionEntry{{ID: 2, Station: station, State: st, User: `VDS\admin`}}}
}

func (s *fakeSess) AttachConsole() error {
	s.b.mu.Lock()
	s.b.attach++
	s.b.mu.Unlock()
	if s.attachErr != nil {
		return s.attachErr
	}
	s.b.setReady(true)
	return nil
}

// ---- JSON-RPC test client ----

type rpcResp struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type rig struct {
	t          *testing.T
	be         *fakeBackend
	sess       *fakeSess
	w          io.Writer
	mu         sync.Mutex
	waiters    map[string]chan rpcResp
	next       int
	localRoot  string
	remoteRoot string
	storeDir   string
	home       string // the agent's state directory (pause switch file)
	store      *client.Store
}

type content struct {
	Type, Text, Data, MimeType string
}

type toolRes struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError"`
}

func (r toolRes) text() string {
	var parts []string
	for _, c := range r.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (r toolRes) images() int {
	n := 0
	for _, c := range r.Content {
		if c.Type == "image" && c.Data != "" && c.MimeType != "" {
			n++
		}
	}
	return n
}

func newRig(t *testing.T, ready, autoWake bool) *rig {
	t.Helper()
	storeDir := t.TempDir()
	t.Setenv("VDSBRIDGE_CLIENT_HOME", storeDir)
	be := newFakeBackend(t, ready)
	sess := &fakeSess{b: be}
	home := t.TempDir()
	srv, err := agent.NewServer(agent.Options{Home: home, Backend: be, Sess: sess, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sctx, scancel := context.WithCancel(context.Background())
	sdone := make(chan struct{})
	go func() { _ = srv.ServeListener(sctx, ln); close(sdone) }()
	t.Cleanup(func() { scancel(); <-sdone; srv.Close() })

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
	if _, err := client.Pair(context.Background(), st, ps, "test-vds", "", true); err != nil {
		t.Fatalf("pair: %v", err)
	}

	rg := &rig{t: t, be: be, sess: sess, waiters: map[string]chan rpcResp{}, localRoot: t.TempDir(), remoteRoot: t.TempDir(), storeDir: storeDir, home: home, store: st}
	ms := mcp.New(mcp.Options{Store: st, AutoWake: autoWake, Version: "test",
		LocalRoots: []string{rg.localRoot, storeDir}, Log: log.New(io.Discard, "", 0)})
	cr, cw := io.Pipe()
	sr, sw := io.Pipe()
	rg.w = cw
	mctx, mcancel := context.WithCancel(context.Background())
	mdone := make(chan struct{})
	go func() { _ = ms.Serve(mctx, cr, sw); sw.Close(); close(mdone) }()
	go func() {
		br := bufio.NewReaderSize(sr, 1<<20)
		for {
			line, err := br.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				var resp rpcResp
				if json.Unmarshal(line, &resp) == nil {
					rg.mu.Lock()
					ch := rg.waiters[string(resp.ID)]
					delete(rg.waiters, string(resp.ID))
					rg.mu.Unlock()
					if ch != nil {
						ch <- resp
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		cw.Close()
		mcancel()
		<-mdone
		for _, j := range be.Local.D.Jobs.List() { // do not leave test sleepers behind
			if j.State == "running" {
				_ = be.Local.D.Jobs.Kill(j.ID)
			}
		}
	})
	return rg
}

func (r *rig) send(v any) {
	b, _ := json.Marshal(v)
	if _, err := r.w.Write(append(b, '\n')); err != nil {
		r.t.Fatalf("write: %v", err)
	}
}

// expect registers a waiter and sends a request; wait() returns the response.
func (r *rig) request(method string, params any) (wait func(timeout time.Duration) (rpcResp, bool), id int) {
	r.mu.Lock()
	r.next++
	id = r.next
	ch := make(chan rpcResp, 1)
	r.waiters[fmt.Sprint(id)] = ch
	r.mu.Unlock()
	r.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return func(d time.Duration) (rpcResp, bool) {
		select {
		case resp := <-ch:
			return resp, true
		case <-time.After(d):
			return rpcResp{}, false
		}
	}, id
}

func (r *rig) rpc(method string, params any) rpcResp {
	r.t.Helper()
	wait, _ := r.request(method, params)
	resp, ok := wait(60 * time.Second)
	if !ok {
		r.t.Fatalf("%s: no response", method)
	}
	return resp
}

func (r *rig) tool(name string, args map[string]any) toolRes {
	r.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	resp := r.rpc("tools/call", map[string]any{"name": name, "arguments": args})
	if resp.Error != nil {
		r.t.Fatalf("%s: protocol error %d %s", name, resp.Error.Code, resp.Error.Message)
	}
	var tr toolRes
	if err := json.Unmarshal(resp.Result, &tr); err != nil {
		r.t.Fatalf("%s: bad result %s", name, resp.Result)
	}
	return tr
}

func mustOK(t *testing.T, name string, r toolRes) toolRes {
	t.Helper()
	if r.IsError {
		t.Fatalf("%s failed: %s", name, r.text())
	}
	return r
}

func mustFail(t *testing.T, name string, r toolRes, contains string) {
	t.Helper()
	if !r.IsError {
		t.Fatalf("%s should have failed, got: %s", name, r.text())
	}
	if !strings.Contains(r.text(), contains) {
		t.Fatalf("%s error %q does not contain %q", name, r.text(), contains)
	}
}

// ---- tests ----

func TestProtocolBasics(t *testing.T) {
	r := newRig(t, true, false)

	resp := r.rpc("initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	var init struct {
		ProtocolVersion string         `json:"protocolVersion"`
		ServerInfo      map[string]any `json:"serverInfo"`
		Instructions    string         `json:"instructions"`
		Capabilities    map[string]any `json:"capabilities"`
	}
	if err := json.Unmarshal(resp.Result, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != "2024-11-05" {
		t.Fatalf("version not echoed: %q", init.ProtocolVersion)
	}
	if init.ServerInfo["name"] != "vdsbridge" || init.Capabilities["tools"] == nil || !strings.Contains(init.Instructions, "untrusted") {
		t.Fatalf("initialize result: %+v", init)
	}
	resp = r.rpc("initialize", map[string]any{"protocolVersion": "1999-01-01"})
	json.Unmarshal(resp.Result, &init)
	if init.ProtocolVersion != "2025-06-18" {
		t.Fatalf("unknown client version should negotiate to latest, got %q", init.ProtocolVersion)
	}

	r.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if resp := r.rpc("ping", nil); resp.Error != nil {
		t.Fatalf("ping: %+v", resp.Error)
	}

	resp = r.rpc("tools/list", nil)
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &list); err != nil {
		t.Fatal(err)
	}
	want := []string{"vds_servers", "vds_status", "vds_wake", "vds_screenshot", "vds_click", "vds_mouse_move", "vds_drag", "vds_scroll",
		"vds_type", "vds_key", "vds_wait", "vds_windows", "vds_clipboard", "vds_exec", "vds_job",
		"vds_file_list", "vds_file_read", "vds_file_write", "vds_file_upload", "vds_file_download", "vds_file_ops"}
	have := map[string]bool{}
	for _, tl := range list.Tools {
		have[tl.Name] = true
		if tl.Description == "" || tl.InputSchema["type"] != "object" {
			t.Errorf("%s: incomplete definition", tl.Name)
		}
		props, _ := tl.InputSchema["properties"].(map[string]any)
		if tl.Name != "vds_servers" && props["server"] == nil {
			t.Errorf("%s: no server argument", tl.Name)
		}
		if req, ok := tl.InputSchema["required"].([]any); ok {
			for _, k := range req {
				if props[fmt.Sprint(k)] == nil {
					t.Errorf("%s: required %v is not a property", tl.Name, k)
				}
			}
		}
	}
	for _, n := range want {
		if !have[n] {
			t.Errorf("tool %s missing", n)
		}
	}
	if len(list.Tools) != len(want) {
		t.Errorf("%d tools, want %d", len(list.Tools), len(want))
	}

	if resp := r.rpc("resources/list", nil); resp.Error == nil || resp.Error.Code != -32601 {
		t.Fatalf("unknown method: %+v", resp.Error)
	}
	if resp := r.rpc("tools/call", map[string]any{"name": "nope", "arguments": map[string]any{}}); resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("unknown tool: %+v", resp.Error)
	}
	// garbage must not kill the session
	r.w.Write([]byte("this is not json\n"))
	if resp := r.rpc("ping", nil); resp.Error != nil {
		t.Fatalf("ping after garbage: %+v", resp.Error)
	}
}

func TestServersAndStatus(t *testing.T) {
	r := newRig(t, true, false)
	if s := mustOK(t, "vds_servers", r.tool("vds_servers", nil)).text(); !strings.Contains(s, "test-vds") || !strings.Contains(s, "127.0.0.1") {
		t.Fatalf("vds_servers: %s", s)
	}
	s := mustOK(t, "vds_status", r.tool("vds_status", nil)).text()
	for _, w := range []string{"Reachable:", "Desktop helper: ready", "VDS\\admin", "Features: exec=true"} {
		if !strings.Contains(s, w) {
			t.Fatalf("vds_status lacks %q:\n%s", w, s)
		}
	}
	mustFail(t, "bad server", r.tool("vds_status", map[string]any{"server": "nope"}), "nope")
}

func TestDesktopFlow(t *testing.T) {
	r := newRig(t, true, false)
	f := false

	// coordinates need a screenshot first
	mustFail(t, "click before screenshot", r.tool("vds_click", map[string]any{"x": 10, "y": 10}), "vds_screenshot")

	shot := mustOK(t, "screenshot", r.tool("vds_screenshot", nil))
	if shot.images() != 1 || !strings.Contains(shot.text(), "1600x900") || !strings.Contains(shot.text(), "(200,100)") {
		t.Fatalf("screenshot result: %+v", shot)
	}
	r.be.mu.Lock()
	last := r.be.shots[len(r.be.shots)-1]
	r.be.mu.Unlock()
	if last.MaxEdge != 1568 || last.Format != "png" || !last.Cursor {
		t.Fatalf("screenshot defaults: %+v", last)
	}

	// click at image (100,200): scale 0.5 -> real (200,400); default returns a fresh screenshot
	res := mustOK(t, "click", r.tool("vds_click", map[string]any{"x": 100, "y": 200}))
	if a := r.be.lastAction(t); a.Type != "click" || a.X != 200 || a.Y != 400 || a.Button != "left" || a.Clicks != 1 {
		t.Fatalf("click action: %+v", a)
	}
	if res.images() != 1 {
		t.Fatalf("click should attach a screenshot: %+v", res)
	}
	mustOK(t, "double click", r.tool("vds_click", map[string]any{"x": 10, "y": 20, "button": "right", "clicks": 2, "hold": []string{"ctrl"}, "screenshot": f}))
	if a := r.be.lastAction(t); a.Button != "right" || a.Clicks != 2 || a.X != 20 || a.Y != 40 || len(a.Hold) != 1 || a.Hold[0] != "ctrl" {
		t.Fatalf("right/double click: %+v", a)
	}
	if res := mustOK(t, "move", r.tool("vds_mouse_move", map[string]any{"x": 800, "y": 450})); res.images() != 0 {
		t.Fatal("mouse_move must not screenshot by default")
	}
	if a := r.be.lastAction(t); a.Type != "move" || a.X != 1600 || a.Y != 900 {
		t.Fatalf("move: %+v", a)
	}
	mustOK(t, "drag", r.tool("vds_drag", map[string]any{"x": 1, "y": 2, "x2": 3, "y2": 4, "screenshot": f}))
	if a := r.be.lastAction(t); a.Type != "drag" || a.X != 2 || a.Y != 4 || a.X2 != 6 || a.Y2 != 8 {
		t.Fatalf("drag: %+v", a)
	}
	mustOK(t, "scroll", r.tool("vds_scroll", map[string]any{"x": 50, "y": 50, "direction": "down", "screenshot": f}))
	if a := r.be.lastAction(t); a.Type != "scroll" || a.Direction != "down" || a.Amount != 3 || a.X != 100 {
		t.Fatalf("scroll: %+v", a)
	}
	mustOK(t, "type", r.tool("vds_type", map[string]any{"text": "merhaba ğüşiöçı", "screenshot": f}))
	if a := r.be.lastAction(t); a.Type != "text" || a.Text != "merhaba ğüşiöçı" {
		t.Fatalf("type: %+v", a)
	}
	mustOK(t, "key", r.tool("vds_key", map[string]any{"keys": "ctrl+shift+t", "screenshot": f}))
	if a := r.be.lastAction(t); a.Type != "key" || a.Keys != "ctrl+shift+t" {
		t.Fatalf("key: %+v", a)
	}

	// outside the image / missing arguments are rejected before anything is sent
	before := len(r.be.actions)
	mustFail(t, "outside", r.tool("vds_click", map[string]any{"x": 5000, "y": 5}), "outside")
	mustFail(t, "no coords", r.tool("vds_click", map[string]any{"x": 5}), "required")
	mustFail(t, "empty key", r.tool("vds_key", map[string]any{"keys": " "}), "required")
	if len(r.be.actions) != before {
		t.Fatal("rejected calls reached the backend")
	}

	// region zoom: image coordinates map onto the real screen, and later clicks use the zoomed image
	mustOK(t, "region", r.tool("vds_screenshot", map[string]any{"region": []float64{100, 100, 200, 100}}))
	r.be.mu.Lock()
	reg := r.be.shots[len(r.be.shots)-1].Region
	r.be.mu.Unlock()
	if len(reg) != 4 || reg[0] != 200 || reg[1] != 200 || reg[2] != 400 || reg[3] != 200 {
		t.Fatalf("region sent to agent: %v", reg)
	}
	mustOK(t, "click in zoom", r.tool("vds_click", map[string]any{"x": 5, "y": 5, "screenshot": f}))
	if a := r.be.lastAction(t); a.X != 205 || a.Y != 205 {
		t.Fatalf("click in zoomed image: %+v", a)
	}
	mustFail(t, "bad region", r.tool("vds_screenshot", map[string]any{"region": []float64{0, 0, 99999, 10}}), "outside")

	// window and clipboard tools
	if s := mustOK(t, "windows", r.tool("vds_windows", nil)).text(); !strings.Contains(s, "hwnd=4242") || !strings.Contains(s, "Notepad") {
		t.Fatalf("windows: %s", s)
	}
	mustOK(t, "focus", r.tool("vds_windows", map[string]any{"action": "focus", "hwnd": 4242}))
	if len(r.be.winActs) != 1 || r.be.winActs[0].HWND != 4242 || r.be.winActs[0].Action != "focus" {
		t.Fatalf("window action: %+v", r.be.winActs)
	}
	mustFail(t, "focus no hwnd", r.tool("vds_windows", map[string]any{"action": "close"}), "hwnd")
	mustOK(t, "clip set", r.tool("vds_clipboard", map[string]any{"action": "set", "text": "pano ğ"}))
	if s := mustOK(t, "clip get", r.tool("vds_clipboard", nil)).text(); s != "pano ğ" {
		t.Fatalf("clipboard: %q", s)
	}

	// wait returns a screenshot after a short pause
	if res := mustOK(t, "wait", r.tool("vds_wait", map[string]any{"seconds": 0.2})); res.images() != 1 {
		t.Fatal("vds_wait should attach a screenshot")
	}
}

func TestNoSessionAndWake(t *testing.T) {
	// auto-wake off: the model is told to call vds_wake
	r := newRig(t, false, false)
	mustFail(t, "screenshot without session", r.tool("vds_screenshot", nil), "vds_wake")
	if s := r.tool("vds_status", nil).text(); !strings.Contains(s, "NOT ready") {
		t.Fatalf("status should say the helper is down: %s", s)
	}

	// explicit wake attaches the disconnected session to the console
	res := mustOK(t, "wake", r.tool("vds_wake", map[string]any{"no_rdp": true}))
	if !strings.Contains(res.text(), "Desktop ready") || r.be.attach != 1 {
		t.Fatalf("wake: %s (attach=%d)", res.text(), r.be.attach)
	}
	mustOK(t, "screenshot after wake", r.tool("vds_screenshot", nil))
	if s := mustOK(t, "wake again", r.tool("vds_wake", nil)).text(); !strings.Contains(s, "already") && !strings.Contains(s, "zaten") {
		t.Fatalf("second wake should be a no-op: %s", s)
	}
	if r.be.attach != 1 {
		t.Fatalf("a ready desktop must not be re-attached (attach=%d)", r.be.attach)
	}

	// auto-wake on: a desktop call that finds no session wakes it once and retries
	r2 := newRig(t, false, true)
	mustOK(t, "auto-wake screenshot", r2.tool("vds_screenshot", nil))
	if r2.be.attach != 1 {
		t.Fatalf("auto-wake attach count %d", r2.be.attach)
	}

	// a failing wake is reported with its steps, and is not retried within the cool-down
	r3 := newRig(t, false, true)
	r3.sess.attachErr = fmt.Errorf("tscon yok")
	r3.sess.station = "Console" // not an RDP session: no mstsc sign-in is attempted
	e1 := r3.tool("vds_screenshot", nil)
	mustFail(t, "failed auto-wake", e1, "masaüstü")
	n := r3.be.attach
	mustFail(t, "second call", r3.tool("vds_screenshot", nil), "vds_wake")
	if r3.be.attach != n {
		t.Fatalf("auto-wake retried inside the cool-down (%d -> %d)", n, r3.be.attach)
	}
}

func TestPausedByUser(t *testing.T) {
	r := newRig(t, true, false)
	mustOK(t, "exec before pause", r.tool("vds_exec", map[string]any{"command": "Write-Output vor"}))
	mustOK(t, "screenshot before pause", r.tool("vds_screenshot", nil)) // click coordinates need one

	if err := agent.WriteControl(r.home, proto.ControlState{Paused: true, Reason: "dur bakalım", By: "test (viewer)", Since: "2026-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"vds_exec", map[string]any{"command": "Write-Output nach"}},
		{"vds_screenshot", nil},
		{"vds_click", map[string]any{"x": 10, "y": 10}},
		{"vds_file_list", map[string]any{"path": r.remoteRoot}},
	} {
		res := r.tool(c.tool, c.args)
		mustFail(t, c.tool, res, "PAUSED BY THE USER")
		if !strings.Contains(res.text(), "Do NOT retry") || !strings.Contains(res.text(), "dur bakalım") {
			t.Fatalf("%s: the model must be told to stop and why: %s", c.tool, res.text())
		}
	}
	if len(r.be.actions) != 0 {
		t.Fatalf("a paused agent let input through: %+v", r.be.actions)
	}
	// vds_status still works and says so
	if s := mustOK(t, "status while paused", r.tool("vds_status", nil)).text(); !strings.Contains(s, "PAUSED BY THE USER") {
		t.Fatalf("status must show the pause: %s", s)
	}

	if err := agent.WriteControl(r.home, proto.ControlState{}); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "exec after resume", r.tool("vds_exec", map[string]any{"command": "Write-Output danach"}))
}

// The app gate: while the live-view app is closed the model gets one unmistakable instruction
// (ask the user, do not retry, do not look for another way in), and nothing reaches the VDS.
func TestAppClosedGate(t *testing.T) {
	t.Setenv("VDS_GATE", "")
	r := newRig(t, true, false)
	r.store.Gate = client.AppGate(r.storeDir)

	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"vds_exec", map[string]any{"command": "Write-Output nach"}},
		{"vds_screenshot", nil},
		{"vds_status", nil},
		{"vds_file_list", map[string]any{"path": r.remoteRoot}},
	} {
		res := r.tool(c.tool, c.args)
		mustFail(t, c.tool, res, "VDS APP CLOSED")
		if !strings.Contains(res.text(), "Do NOT retry") {
			t.Fatalf("%s: the model must be told to stop: %s", c.tool, res.text())
		}
	}
	if len(r.be.actions) != 0 {
		t.Fatalf("a closed app let input through: %+v", r.be.actions)
	}
	// the list of servers still works (it is local) and says why nothing else does
	if s := mustOK(t, "vds_servers", r.tool("vds_servers", nil)).text(); !strings.Contains(s, "test-vds") || !strings.Contains(s, "VDS APP CLOSED") {
		t.Fatalf("vds_servers must name the server and the closed app:\n%s", s)
	}

	release, _, err := client.HoldViewerLock(r.storeDir)
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, "exec with the app open", r.tool("vds_exec", map[string]any{"command": "Write-Output offen"}))
	if s := mustOK(t, "vds_servers (open)", r.tool("vds_servers", nil)).text(); strings.Contains(s, "VDS APP CLOSED") {
		t.Fatalf("the open app must not be reported closed:\n%s", s)
	}
	release()
	mustFail(t, "exec after closing the app", r.tool("vds_exec", map[string]any{"command": "Write-Output zu"}), "VDS APP CLOSED")
}

func TestExecAndJobs(t *testing.T) {
	r := newRig(t, true, false)

	res := mustOK(t, "exec", r.tool("vds_exec", map[string]any{"command": `Write-Output "merhaba ğüşiöçı"; [Console]::Error.WriteLine("hata satırı"); exit 3`}))
	s := res.text()
	for _, w := range []string{"exit_code: 3", "merhaba ğüşiöçı", "hata satırı", "ran_as: user"} {
		if !strings.Contains(s, w) {
			t.Fatalf("exec result lacks %q:\n%s", w, s)
		}
	}
	if s := mustOK(t, "cmd", r.tool("vds_exec", map[string]any{"command": "echo %OS%", "shell": "cmd"})).text(); !strings.Contains(s, "Windows_NT") {
		t.Fatalf("cmd exec: %s", s)
	}
	dir := t.TempDir()
	if s := mustOK(t, "cwd", r.tool("vds_exec", map[string]any{"command": "(Get-Location).Path", "cwd": dir})).text(); !strings.Contains(strings.ToLower(s), strings.ToLower(filepath.Base(dir))) { // temp paths may print as 8.3 short names
		t.Fatalf("cwd: %s", s)
	}
	mustFail(t, "empty command", r.tool("vds_exec", map[string]any{"command": "  "}), "required")

	slow := r.tool("vds_exec", map[string]any{"command": "Start-Sleep 30", "timeout_sec": 1})
	mustFail(t, "timeout", slow, "TIMED OUT")

	// background job lifecycle
	st := mustOK(t, "bg start", r.tool("vds_exec", map[string]any{"command": "Write-Output 'one'; Start-Sleep 1; Write-Output 'two'", "background": true})).text()
	idx := strings.Index(st, "job ")
	if idx < 0 {
		t.Fatalf("no job id in %q", st)
	}
	id := strings.Fields(st[idx+4:])[0]
	if !strings.HasPrefix(id, "u-") {
		t.Fatalf("job id %q", id)
	}
	if l := mustOK(t, "job list", r.tool("vds_job", nil)).text(); !strings.Contains(l, id) {
		t.Fatalf("job list lacks %s: %s", id, l)
	}
	var out string
	var next int64
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		o := mustOK(t, "job output", r.tool("vds_job", map[string]any{"action": "output", "id": id, "offset": next})).text()
		head, body, _ := strings.Cut(o, "\n")
		out += body
		if i := strings.Index(head, "next_offset: "); i >= 0 {
			fmt.Sscan(head[i+len("next_offset: "):], &next)
		}
		if strings.Contains(head, "state: exited") {
			break
		}
	}
	if !strings.Contains(out, "one") || !strings.Contains(out, "two") {
		t.Fatalf("job output: %q", out)
	}
	if s := mustOK(t, "job status", r.tool("vds_job", map[string]any{"action": "status", "id": id})).text(); !strings.Contains(s, "exited") || !strings.Contains(s, "exit=0") {
		t.Fatalf("job status: %s", s)
	}
	mustFail(t, "job no id", r.tool("vds_job", map[string]any{"action": "status"}), "id")
	mustFail(t, "bad action", r.tool("vds_job", map[string]any{"action": "dance", "id": id}), "unknown action")

	// kill a running job
	st = mustOK(t, "bg sleeper", r.tool("vds_exec", map[string]any{"command": "Start-Sleep 60", "background": true})).text()
	id2 := strings.Fields(st[strings.Index(st, "job ")+4:])[0]
	mustOK(t, "kill", r.tool("vds_job", map[string]any{"action": "kill", "id": id2}))
	time.Sleep(500 * time.Millisecond)
	if s := mustOK(t, "status killed", r.tool("vds_job", map[string]any{"action": "status", "id": id2})).text(); strings.Contains(s, "running") {
		t.Fatalf("job still running after kill: %s", s)
	}
}

func TestFileTools(t *testing.T) {
	r := newRig(t, true, false)
	rp := func(p string) string { return filepath.Join(r.remoteRoot, p) }
	lp := func(p string) string { return filepath.Join(r.localRoot, p) }

	content := "Merhaba dünya\nİkinci satır ğüşıöç\n"
	mustOK(t, "write", r.tool("vds_file_write", map[string]any{"path": rp(`sub\a.txt`), "content": content}))
	mustFail(t, "write exists", r.tool("vds_file_write", map[string]any{"path": rp(`sub\a.txt`), "content": "x"}), "")
	mustOK(t, "write overwrite", r.tool("vds_file_write", map[string]any{"path": rp(`sub\a.txt`), "content": content, "overwrite": true}))
	if b, _ := os.ReadFile(rp(`sub\a.txt`)); string(b) != content {
		t.Fatalf("remote bytes: %q", b)
	}
	mustOK(t, "write bom", r.tool("vds_file_write", map[string]any{"path": rp("bom.ps1"), "content": "# ğ", "bom": true}))
	if b, _ := os.ReadFile(rp("bom.ps1")); !bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("bom missing: %q", b)
	}

	if s := mustOK(t, "read", r.tool("vds_file_read", map[string]any{"path": rp(`sub\a.txt`)})).text(); !strings.Contains(s, "İkinci satır ğüşıöç") {
		t.Fatalf("read: %s", s)
	}
	if s := mustOK(t, "read bom", r.tool("vds_file_read", map[string]any{"path": rp("bom.ps1")})).text(); !strings.Contains(s, "# ğ") || strings.Contains(s, "\ufeff") {
		t.Fatalf("read bom: %q", s)
	}
	if s := mustOK(t, "read trunc", r.tool("vds_file_read", map[string]any{"path": rp(`sub\a.txt`), "max_bytes": 3})).text(); !strings.Contains(s, "truncated") {
		t.Fatalf("truncation note missing: %s", s)
	}
	// UTF-16 with BOM (PowerShell's default Out-File encoding)
	u16 := []byte{0xFF, 0xFE}
	for _, c := range "utf16 ğ" {
		u16 = append(u16, byte(c), byte(c>>8))
	}
	os.WriteFile(rp("u16.txt"), u16, 0o644)
	if s := mustOK(t, "read utf16", r.tool("vds_file_read", map[string]any{"path": rp("u16.txt")})).text(); !strings.Contains(s, "utf16 ğ") {
		t.Fatalf("utf16: %q", s)
	}
	os.WriteFile(rp("bin.dat"), []byte{1, 2, 0, 3, 0xff, 0xfe, 0xfd}, 0o644)
	mustFail(t, "read binary", r.tool("vds_file_read", map[string]any{"path": rp("bin.dat")}), "not a text file")
	mustFail(t, "read dir", r.tool("vds_file_read", map[string]any{"path": rp("sub")}), "directory")
	mustFail(t, "read missing", r.tool("vds_file_read", map[string]any{"path": rp("nope.txt")}), "does not exist")

	if s := mustOK(t, "list", r.tool("vds_file_list", map[string]any{"path": rp("sub")})).text(); !strings.Contains(s, "a.txt") {
		t.Fatalf("list: %s", s)
	}

	// upload / download with hashes
	payload := bytes.Repeat([]byte("0123456789abcdef"), 70000) // ~1.1 MB
	os.WriteFile(lp("big.bin"), payload, 0o644)
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])
	if s := mustOK(t, "upload", r.tool("vds_file_upload", map[string]any{"local_path": lp("big.bin"), "remote_path": rp("up/big.bin")})).text(); !strings.Contains(s, "Uploaded") {
		t.Fatalf("upload: %s", s)
	}
	if s := mustOK(t, "hash", r.tool("vds_file_ops", map[string]any{"op": "hash", "path": rp("up/big.bin")})).text(); !strings.Contains(s, want) {
		t.Fatalf("remote hash differs: %s (want %s)", s, want)
	}
	mustFail(t, "upload exists", r.tool("vds_file_upload", map[string]any{"local_path": lp("big.bin"), "remote_path": rp("up/big.bin")}), "")
	mustOK(t, "download", r.tool("vds_file_download", map[string]any{"remote_path": rp("up/big.bin"), "local_path": lp("back.bin")}))
	if b, _ := os.ReadFile(lp("back.bin")); !bytes.Equal(b, payload) {
		t.Fatal("downloaded bytes differ")
	}
	mustFail(t, "download exists", r.tool("vds_file_download", map[string]any{"remote_path": rp("up/big.bin"), "local_path": lp("back.bin")}), "")
	mustOK(t, "download overwrite", r.tool("vds_file_download", map[string]any{"remote_path": rp("up/big.bin"), "local_path": lp("back.bin"), "overwrite": true}))
	// into an existing folder keeps the remote name
	os.MkdirAll(lp("inbox"), 0o755)
	mustOK(t, "download into folder", r.tool("vds_file_download", map[string]any{"remote_path": rp("up/big.bin"), "local_path": lp("inbox") + `\`}))
	if _, err := os.Stat(lp(`inbox\big.bin`)); err != nil {
		t.Fatalf("download into folder: %v", err)
	}

	// folders travel as zips
	os.MkdirAll(lp(`proj\src`), 0o755)
	os.WriteFile(lp(`proj\main.go`), []byte("package main"), 0o644)
	os.WriteFile(lp(`proj\src\x.txt`), []byte("x"), 0o644)
	mustOK(t, "upload dir", r.tool("vds_file_upload", map[string]any{"local_path": lp("proj"), "remote_path": rp("proj")}))
	if b, err := os.ReadFile(rp(`proj\src\x.txt`)); err != nil || string(b) != "x" {
		t.Fatalf("dir upload: %v %q", err, b)
	}
	mustOK(t, "download dir", r.tool("vds_file_download", map[string]any{"remote_path": rp("proj"), "local_path": lp("proj-back")}))
	if b, err := os.ReadFile(lp(`proj-back\main.go`)); err != nil || string(b) != "package main" {
		t.Fatalf("dir download: %v %q", err, b)
	}

	// local path policy
	outside := filepath.Join(filepath.Dir(r.localRoot), "outside.txt")
	mustFail(t, "upload outside", r.tool("vds_file_upload", map[string]any{"local_path": outside, "remote_path": rp("o.txt")}), "outside")
	mustFail(t, "download outside", r.tool("vds_file_download", map[string]any{"remote_path": rp("up/big.bin"), "local_path": outside}), "outside")
	mustFail(t, "traversal", r.tool("vds_file_download", map[string]any{"remote_path": rp("up/big.bin"), "local_path": lp(`..\evil.bin`)}), "outside")
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("a file was written outside the allowed roots")
	}
	mustFail(t, "client key store", r.tool("vds_file_upload", map[string]any{"local_path": filepath.Join(r.storeDir, "profiles.json"), "remote_path": rp("p.json")}), "key store")

	// file ops
	mustOK(t, "mkdir", r.tool("vds_file_ops", map[string]any{"op": "mkdir", "path": rp(`ops\deep\er`)}))
	mustOK(t, "copy", r.tool("vds_file_ops", map[string]any{"op": "copy", "path": rp(`sub\a.txt`), "dest": rp(`ops\a-copy.txt`)}))
	mustOK(t, "move", r.tool("vds_file_ops", map[string]any{"op": "move", "path": rp(`ops\a-copy.txt`), "dest": rp(`ops\a-moved.txt`)}))
	if _, err := os.Stat(rp(`ops\a-moved.txt`)); err != nil {
		t.Fatalf("move: %v", err)
	}
	mustFail(t, "delete non-recursive", r.tool("vds_file_ops", map[string]any{"op": "delete", "path": rp("ops")}), "")
	mustOK(t, "delete recursive", r.tool("vds_file_ops", map[string]any{"op": "delete", "path": rp("ops"), "recursive": true}))
	if _, err := os.Stat(rp("ops")); err == nil {
		t.Fatal("ops dir still exists")
	}
	mustFail(t, "bad op", r.tool("vds_file_ops", map[string]any{"op": "explode", "path": rp("x")}), "")
}

func TestCancellationAndConcurrency(t *testing.T) {
	r := newRig(t, true, false)
	// a long call is cancelled by the client: no response for it, and other calls keep working
	wait, id := r.request("tools/call", map[string]any{"name": "vds_exec", "arguments": map[string]any{"command": "Start-Sleep 30"}})
	time.Sleep(700 * time.Millisecond)
	r.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id, "reason": "test"}})
	if resp := r.rpc("ping", nil); resp.Error != nil {
		t.Fatal("ping failed while a call was in flight")
	}
	if _, got := wait(1500 * time.Millisecond); got {
		t.Fatal("a cancelled request must not be answered")
	}

	// calls run concurrently: a slow exec does not block a fast status call
	slow, _ := r.request("tools/call", map[string]any{"name": "vds_exec", "arguments": map[string]any{"command": "Start-Sleep 3; 'slow done'"}})
	t0 := time.Now()
	mustOK(t, "status during exec", r.tool("vds_status", nil))
	if d := time.Since(t0); d > 2500*time.Millisecond {
		t.Fatalf("status was blocked behind the slow call (%v)", d)
	}
	resp, ok := slow(30 * time.Second)
	if !ok {
		t.Fatal("slow call never answered")
	}
	if !strings.Contains(string(resp.Result), "slow done") {
		t.Fatalf("slow result: %s", resp.Result)
	}
}

func TestDefaultLocalRoots(t *testing.T) {
	roots := mcp.DefaultLocalRoots()
	if len(roots) < 2 {
		t.Fatalf("roots: %v", roots)
	}
	got := mcp.ParseRoots(`C:\a; D:\b;;`)
	if len(got) != 2 || got[0] != `C:\a` || got[1] != `D:\b` {
		t.Fatalf("ParseRoots: %q", got)
	}
}
