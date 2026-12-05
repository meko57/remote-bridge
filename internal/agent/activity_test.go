package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"vdsbridge/internal/proto"
)

var (
	mcpSrc    = map[string]string{proto.HeaderSource: "mcp"}
	viewerSrc = map[string]string{proto.HeaderSource: "viewer"}
)

// blockBackend is a fake desktop whose "input" blocks until the call is cancelled.
type blockBackend struct {
	*fakeBackend
	started chan struct{}
}

func (b *blockBackend) Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error) {
	if op == "input" {
		select {
		case b.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	return b.fakeBackend.Call(ctx, op, args, data)
}

func TestActivityFeedRecordsActions(t *testing.T) {
	fb := &fakeBackend{ready: true}
	h := startServer(t, nil, fb)
	c := h.pair("watcher")

	long := strings.Repeat("ş", 300)
	acts := []proto.InputAction{{Type: "click", X: 1200, Y: 340, Button: "left"}, {Type: "text", Text: long}}
	if r := h.do(c, "POST", "/v1/desktop/input", jb(proto.InputRequest{Actions: acts}), mcpSrc); r.Status != 200 {
		t.Fatalf("input: %d %s", r.Status, r.Body)
	}
	h.do(c, "PUT", "/v1/desktop/clipboard", jb(proto.ClipboardRequest{Text: "cok-gizli-pano"}), mcpSrc)
	h.do(c, "GET", "/v1/desktop/screenshot", nil, mcpSrc)
	// passive viewer traffic and status reads must not show up in the feed
	h.do(c, "GET", "/v1/desktop/screenshot?cursor=0&format=jpeg", nil, viewerSrc)
	h.do(c, "GET", "/v1/info", nil, viewerSrc)

	var b proto.ActivityBatch
	h.do(c, "GET", "/v1/activity", nil, viewerSrc).into(t, &b)
	if b.Epoch == "" || b.Last == 0 || b.Control.Paused {
		t.Fatalf("batch: %+v", b)
	}
	var start, end, shot, clip *proto.Activity
	for i := range b.Items {
		it := &b.Items[i]
		switch {
		case it.Kind == "input" && it.Phase == "start":
			start = it
		case it.Kind == "input" && it.Phase == "end":
			end = it
		case it.Kind == "screenshot":
			if shot != nil {
				t.Fatalf("viewer'ın pasif görüntüsü akışa girmiş: %+v", b.Items)
			}
			shot = it
		case it.Kind == "clipboard":
			clip = it
		}
		if strings.Contains(it.Summary, "cok-gizli-pano") {
			t.Fatalf("pano metni akışta: %+v", it)
		}
	}
	if start == nil || end == nil || shot == nil || clip == nil {
		t.Fatalf("beklenen kayıtlar yok: start=%v end=%v shot=%v clip=%v\n%+v", start, end, shot, clip, b.Items)
	}
	if start.ID == 0 || start.ID != end.ID || start.Seq >= end.Seq {
		t.Fatalf("start/end eşleşmiyor: %+v %+v", start, end)
	}
	if len(start.Actions) != 2 || start.Actions[0].X != 1200 || start.Actions[0].Y != 340 || start.Source != "mcp" || start.Client != "watcher" {
		t.Fatalf("start: %+v", start)
	}
	if n := len([]rune(start.Actions[1].Text)); n > 125 {
		t.Fatalf("yazılan metin kısaltılmadı (%d rune)", n)
	}
	if end.Status != 200 || end.Ms < 0 {
		t.Fatalf("end: %+v", end)
	}

	// polling again from the last position: nothing new, and an old epoch resets the caller
	var b2 proto.ActivityBatch
	h.do(c, "GET", "/v1/activity?epoch="+b.Epoch+"&after="+itoa(b.Last), nil, viewerSrc).into(t, &b2)
	if len(b2.Items) != 0 || b2.Reset {
		t.Fatalf("yeni kayıt beklenmiyordu: %+v", b2)
	}
	var b3 proto.ActivityBatch
	h.do(c, "GET", "/v1/activity?epoch=eskiepoch&after=99", nil, viewerSrc).into(t, &b3)
	if !b3.Reset || len(b3.Items) == 0 {
		t.Fatalf("epoch uyuşmazlığı reset olmalı: %+v", b3)
	}

	// audit: viewer reads are not logged one by one, sources are
	h.srv.Audit.Close()
	raw, _ := os.ReadFile(filepath.Join(LogDir(h.home), "audit.log"))
	if strings.Contains(string(raw), `"source":"viewer"`) {
		t.Fatalf("viewer okumaları denetim günlüğünü dolduruyor:\n%s", raw)
	}
	if !strings.Contains(string(raw), `"source":"mcp"`) {
		t.Fatalf("denetim günlüğünde kaynak yok:\n%s", raw)
	}
}

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }

func TestActivityLongPollWakes(t *testing.T) {
	h := startServer(t, nil, &fakeBackend{ready: true})
	c := h.pair("poll")
	var first proto.ActivityBatch
	h.do(c, "GET", "/v1/activity?wait=5", nil, viewerSrc).into(t, &first) // epoch unknown: answers at once
	if first.Epoch == "" {
		t.Fatalf("ilk çağrı epoch dönmeli: %+v", first)
	}
	got := make(chan proto.ActivityBatch, 1)
	go func() {
		var b proto.ActivityBatch
		h.do(c, "GET", "/v1/activity?wait=10&epoch="+first.Epoch+"&after="+itoa(first.Last), nil, viewerSrc).into(t, &b)
		got <- b
	}()
	time.Sleep(300 * time.Millisecond)
	t0 := time.Now()
	h.do(c, "POST", "/v1/desktop/input", jb(proto.InputRequest{Actions: []proto.InputAction{{Type: "move", X: 5, Y: 6}}}), mcpSrc)
	select {
	case b := <-got:
		if len(b.Items) == 0 || time.Since(t0) > 3*time.Second {
			t.Fatalf("uzun yoklama geç/boş döndü: %+v (%v)", b, time.Since(t0))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("uzun yoklama yeni kayıtla uyanmadı")
	}
	var idle proto.ActivityBatch
	h.do(c, "GET", "/v1/activity?wait=1&epoch="+first.Epoch+"&after=9999", nil, viewerSrc).into(t, &idle)
	if !idle.Reset { // after > last: the caller is told to start over
		t.Fatalf("gelecekteki konum reset olmalı: %+v", idle)
	}
}

func TestPauseBlocksAndCancels(t *testing.T) {
	fb := &fakeBackend{ready: true}
	bb := &blockBackend{fakeBackend: fb, started: make(chan struct{}, 1)}
	h := startServer(t, nil, bb)
	c := h.pair("guarded")

	// a call in flight is cancelled by the pause and answered 423
	type result struct {
		status int
		code   string
	}
	done := make(chan result, 1)
	go func() {
		r := h.do(c, "POST", "/v1/desktop/input", jb(proto.InputRequest{Actions: []proto.InputAction{{Type: "wait", DelayMs: 20000}}}), mcpSrc)
		done <- result{r.Status, r.code()}
	}()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("girdi çağrısı arka uca ulaşmadı")
	}
	var st proto.ControlState
	r := h.do(c, "POST", "/v1/control", jb(proto.ControlRequest{Paused: true, Reason: "deneme"}), viewerSrc)
	r.into(t, &st)
	if r.Status != 200 || !st.Paused || st.Reason != "deneme" || !strings.Contains(st.By, "guarded") || !strings.Contains(st.By, "viewer") {
		t.Fatalf("pause: %d %s", r.Status, r.Body)
	}
	select {
	case res := <-done:
		if res.status != 423 || res.code != "paused" {
			t.Fatalf("uçuştaki çağrı 423/paused dönmeliydi: %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("duraklatma uçuştaki çağrıyı iptal etmedi")
	}

	// everything that acts is refused, with the reason
	for _, req := range []struct{ method, path string }{
		{"POST", "/v1/exec"}, {"POST", "/v1/jobs"}, {"GET", "/v1/fs/list?path=C:%5C"}, {"GET", "/v1/desktop/screenshot"},
		{"POST", "/v1/desktop/input"}, {"GET", "/v1/desktop/windows"}, {"GET", "/v1/desktop/clipboard"}, {"POST", "/v1/session/attach-console"},
	} {
		var body []byte
		if req.method == "POST" {
			body = jb(map[string]any{"command": "x", "op": "list", "actions": []any{}})
		}
		r := h.do(c, req.method, req.path, body, mcpSrc)
		if r.Status != 423 || r.code() != "paused" || !strings.Contains(string(r.Body), "deneme") {
			t.Fatalf("%s %s duraklatılmışken: %d %s", req.method, req.path, r.Status, r.Body)
		}
	}
	// a request without any source header is refused too
	if r := h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "x"}), nil); r.Status != 423 {
		t.Fatalf("kaynaksız istek: %d", r.Status)
	}
	// ...but status reads, the activity feed and the viewer's passive screen reads still work
	var info proto.Info
	if r := h.do(c, "GET", "/v1/info", nil, mcpSrc); r.Status != 200 {
		t.Fatalf("info: %d", r.Status)
	} else {
		r.into(t, &info)
	}
	if !info.Control.Paused {
		t.Fatalf("info duraklatmayı göstermiyor: %+v", info.Control)
	}
	if r := h.do(c, "GET", "/v1/desktop/screenshot?cursor=0", nil, viewerSrc); r.Status != 200 {
		t.Fatalf("viewer ekran okuması duraklatmada çalışmalı: %d %s", r.Status, r.Body)
	}
	if r := h.do(c, "GET", "/v1/session/status", nil, mcpSrc); r.Status != 200 {
		t.Fatalf("session status: %d", r.Status)
	}
	var b proto.ActivityBatch
	h.do(c, "GET", "/v1/activity", nil, viewerSrc).into(t, &b)
	var sawControl, sawRefused bool
	for _, it := range b.Items {
		if it.Kind == "control" && strings.Contains(it.Summary, "DURDURULDU") {
			sawControl = true
		}
		if it.Kind == "exec" && it.Status == 423 {
			sawRefused = true
		}
	}
	if !b.Control.Paused || !sawControl || !sawRefused {
		t.Fatalf("akış duraklatmayı/reddedilen çağrıyı göstermiyor (control=%v refused=%v): %+v", sawControl, sawRefused, b)
	}

	// resume
	h.do(c, "POST", "/v1/control", jb(proto.ControlRequest{Paused: false}), viewerSrc).into(t, &st)
	if st.Paused {
		t.Fatalf("resume: %+v", st)
	}
	if r := h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Write-Output merhaba"}), mcpSrc); r.Status != 200 {
		t.Fatalf("devamdan sonra exec: %d %s", r.Status, r.Body)
	}
}

func TestPauseCancelsRunningCommand(t *testing.T) {
	h := startServer(t, nil, &fakeBackend{ready: false}) // no session: runs as SYSTEM in-process
	c := h.pair("runner")
	done := make(chan resp, 1)
	go func() {
		done <- h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Start-Sleep -Seconds 60", TimeoutSec: 90}), mcpSrc)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var b proto.ActivityBatch
		h.do(c, "GET", "/v1/activity", nil, viewerSrc).into(t, &b)
		started := false
		for _, it := range b.Items {
			if it.Kind == "exec" && it.Phase == "start" {
				started = true
			}
		}
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("exec başlangıç kaydı akışta yok")
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(700 * time.Millisecond) // let the shell start
	t0 := time.Now()
	h.do(c, "POST", "/v1/control", jb(proto.ControlRequest{Paused: true}), viewerSrc)
	select {
	case r := <-done:
		if r.Status != 423 || r.code() != "paused" {
			t.Fatalf("çalışan komut 423 dönmeli: %d %s", r.Status, r.Body)
		}
		if time.Since(t0) > 10*time.Second {
			t.Fatalf("iptal çok geç: %v", time.Since(t0))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("duraklatma çalışan komutu durdurmadı")
	}
}

func TestPauseFileAndFailClosed(t *testing.T) {
	h := startServer(t, nil, &fakeBackend{ready: true})
	c := h.pair("filectl")

	// `vdsagent pause` edits the file; the running agent follows
	if err := WriteControl(h.home, proto.ControlState{Paused: true, Reason: "yerelde durduruldu", By: "vdsagent"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool {
		return h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "x"}), mcpSrc).Status == 423
	})
	if err := WriteControl(h.home, proto.ControlState{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool {
		return h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Write-Output 1"}), mcpSrc).Status == 200
	})

	// the state survives a restart; an unreadable file keeps the agent paused
	if err := WriteControl(h.home, proto.ControlState{Paused: true, Reason: "kalıcı"}); err != nil {
		t.Fatal(err)
	}
	if st := NewControl(h.home, nil).State(); !st.Paused || st.Reason != "kalıcı" {
		t.Fatalf("durum kalıcı değil: %+v", st)
	}
	if err := os.WriteFile(ControlPath(h.home), []byte("{bozuk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := NewControl(h.home, nil).State(); !st.Paused {
		t.Fatalf("bozuk dosya duraklatmalı (fail closed): %+v", st)
	}
	_ = os.Remove(ControlPath(h.home))
	if st := NewControl(h.home, nil).State(); st.Paused {
		t.Fatalf("dosya yokken duraklatılmamalı: %+v", st)
	}
}

func TestUnknownSourceIsRecordedAsOther(t *testing.T) {
	h := startServer(t, nil, &fakeBackend{ready: true})
	c := h.pair("src")
	h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Write-Output 1"}), map[string]string{proto.HeaderSource: "evil viewer"})
	h.do(c, "POST", "/v1/exec", jb(proto.ExecRequest{Command: "Write-Output 2"}), map[string]string{proto.HeaderSource: "VIEWER "})
	h.srv.Audit.Close()
	raw, _ := os.ReadFile(filepath.Join(LogDir(h.home), "audit.log"))
	if !strings.Contains(string(raw), `"source":"other"`) {
		t.Fatalf("bilinmeyen kaynak 'other' olmalı:\n%s", raw)
	}
}

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for {
		if cond() {
			return
		}
		if time.Now().After(end) {
			t.Fatal("koşul zamanında sağlanmadı")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
