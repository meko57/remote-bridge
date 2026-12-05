package ops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"vdsbridge/internal/agent/ipc"
	"vdsbridge/internal/proto"
)

func newD(t *testing.T) *Dispatcher {
	t.Helper()
	return New(tempDir(t), 1<<20)
}

func call(t *testing.T, d *Dispatcher, op string, args any) (json.RawMessage, []byte, error) {
	t.Helper()
	var raw json.RawMessage
	if args != nil {
		b, _ := json.Marshal(args)
		raw = b
	}
	return d.Handle(context.Background(), op, raw, nil)
}

func TestExecAndJobs(t *testing.T) {
	d := newD(t)
	raw, _, err := call(t, d, "exec", proto.ExecRequest{Command: "Write-Output 'merhaba ğüşiöç'; exit 3", TimeoutSec: 60})
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ExecResult
	_ = json.Unmarshal(raw, &res)
	if res.ExitCode != 3 || !strings.Contains(res.Stdout, "merhaba ğüşiöç") || res.RanAs != "user" {
		t.Fatalf("exec: %+v", res)
	}

	raw, _, err = call(t, d, "job_start", proto.ExecRequest{Command: "Start-Sleep -Milliseconds 400; Write-Output 'iş bitti'"})
	if err != nil {
		t.Fatal(err)
	}
	var ji proto.JobInfo
	_ = json.Unmarshal(raw, &ji)
	if !strings.HasPrefix(ji.ID, "u-") {
		t.Fatalf("kullanıcı iş kimliği u- ile başlamalı: %+v", ji)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		raw, _, err = call(t, d, "job_status", proto.JobRequest{ID: ji.ID})
		if err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &ji)
		if ji.State != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("iş bitmedi")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ji.State != "exited" || ji.ExitCode != 0 {
		t.Fatalf("iş durumu: %+v", ji)
	}
	raw, _, _ = call(t, d, "job_output", proto.JobRequest{ID: ji.ID})
	var jo proto.JobOutput
	_ = json.Unmarshal(raw, &jo)
	if !strings.Contains(jo.Output, "iş bitti") {
		t.Fatalf("iş çıktısı: %+v", jo)
	}

	// kill a long job
	raw, _, _ = call(t, d, "job_start", proto.ExecRequest{Command: "Start-Sleep 120"})
	_ = json.Unmarshal(raw, &ji)
	time.Sleep(300 * time.Millisecond)
	if _, _, err := call(t, d, "job_kill", proto.JobRequest{ID: ji.ID}); err != nil {
		t.Fatal(err)
	}
	raw, _, _ = call(t, d, "job_list", nil)
	var list []proto.JobInfo
	_ = json.Unmarshal(raw, &list)
	if len(list) < 2 {
		t.Fatalf("iş listesi: %+v", list)
	}
}

func TestBadRequestsKeepStatus(t *testing.T) {
	d := newD(t)
	check := func(op string, args any, want int) {
		t.Helper()
		_, _, err := call(t, d, op, args)
		var oe *proto.OpError
		if !errors.As(err, &oe) || oe.Status != want {
			t.Errorf("%s: beklenen %d, gelen %v", op, want, err)
		}
	}
	check("nonsense", nil, 400)
	check("exec", proto.ExecRequest{Command: "  "}, 400)
	check("job_status", proto.JobRequest{}, 400)
	check("job_status", proto.JobRequest{ID: "u-yok"}, 404)
	check("job_output", proto.JobRequest{ID: "u-yok"}, 404)
	check("input", proto.InputRequest{}, 400)
	check("input", proto.InputRequest{Actions: []proto.InputAction{{Type: "dans"}}}, 400)
	check("window_action", proto.WindowActionRequest{HWND: 1, Action: "focus"}, 404)
	if _, _, err := d.Handle(context.Background(), "exec", json.RawMessage(`{"command": 5}`), nil); err == nil {
		t.Error("geçersiz JSON kabul edildi")
	}
}

// The helper protocol end to end: Dispatcher behind ipc.Serve, driven through a Conn over
// in-memory pipes (the real helper uses inherited anonymous pipes with the same framing).
func TestHelperOverIPC(t *testing.T) {
	d := newD(t)
	reqR, reqW := io.Pipe()
	resR, resW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- ipc.Serve(ctx, reqR, resW, d.Handle, SelfStatus("helper"))
		resW.Close()
	}()
	c := ipc.NewConn(resR, reqW, reqW)
	hs, err := c.Hello(5 * time.Second)
	if err != nil || hs.Mode != "helper" || !hs.Ready || hs.PID == 0 {
		t.Fatalf("hello: %+v %v", hs, err)
	}

	raw, _, err := c.Call(context.Background(), "exec", proto.ExecRequest{Command: "Write-Output 'boru üzerinden'"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ExecResult
	_ = json.Unmarshal(raw, &res)
	if !strings.Contains(res.Stdout, "boru üzerinden") {
		t.Fatalf("exec: %+v", res)
	}

	// a cancelled exec must stop the child promptly, not run for its full timeout
	cctx, ccancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer ccancel()
	start := time.Now()
	_, _, err = c.Call(cctx, "exec", proto.ExecRequest{Command: "Start-Sleep 60", TimeoutSec: 120}, nil)
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("iptal edilen exec: %v (%v)", err, time.Since(start))
	}

	// read-only desktop calls: binary payload through the pipe
	if raw, img, err := c.Call(context.Background(), "screenshot", proto.ScreenshotArgs{MaxEdge: 300, Format: "png"}, nil); err != nil {
		var oe *proto.OpError
		if errors.As(err, &oe) && oe.Status == 503 {
			t.Logf("masaüstü yok, görüntü atlandı: %v", err)
		} else {
			t.Fatalf("screenshot: %v", err)
		}
	} else {
		var meta proto.ScreenMeta
		_ = json.Unmarshal(raw, &meta)
		if len(img) < 100 || img[1] != 'P' || img[2] != 'N' || img[3] != 'G' || meta.Width == 0 {
			t.Fatalf("görüntü/meta bozuk: %d bayt %+v", len(img), meta)
		}
	}
	if _, _, err := c.Call(context.Background(), "display", nil, nil); err != nil {
		t.Fatalf("display: %v", err)
	}

	// service goes away -> helper loop ends cleanly
	c.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("helper çıkışı: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bağlantı kapanınca helper durmadı")
	}
	cancel()
}

func TestLocalBackend(t *testing.T) {
	l := &Local{D: newD(t)}
	if err := l.Ensure(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	st := l.Status()
	if st.Mode != "local" || !st.Ready || st.PID == 0 || st.User == "" {
		t.Fatalf("durum: %+v", st)
	}
	raw, _, err := l.Call(context.Background(), "exec", proto.ExecRequest{Command: "Write-Output yerel"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ExecResult
	_ = json.Unmarshal(raw, &res)
	if !strings.Contains(res.Stdout, "yerel") {
		t.Fatalf("exec: %+v", res)
	}
}

// tempDir is t.TempDir() with a patient cleanup: on a slow machine a finished background job can
// still hold its log files for a moment, which makes the plain RemoveAll fail on Windows.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "vdsbridge-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}
