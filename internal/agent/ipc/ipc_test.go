package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"vdsbridge/internal/proto"
)

// pair wires a Conn to a Serve loop over two in-memory pipes, like the anonymous pipes
// between the service and the helper.
func pair(t *testing.T, h Handler) (*Conn, func()) {
	t.Helper()
	reqR, reqW := io.Pipe() // service -> helper
	resR, resW := io.Pipe() // helper -> service
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = Serve(ctx, reqR, resW, h, proto.HelperStatus{Mode: "helper", Ready: true, Session: 3, User: `VDS\admin`, Elevated: true, PID: 42})
		resW.Close()
	}()
	c := NewConn(resR, reqW, reqW)
	return c, func() {
		c.Close()
		cancel()
		wg.Wait()
	}
}

func TestHelloAndEcho(t *testing.T) {
	c, stop := pair(t, func(ctx context.Context, op string, args json.RawMessage, data []byte) (json.RawMessage, []byte, error) {
		return args, append([]byte(op+":"), data...), nil
	})
	defer stop()
	hs, err := c.Hello(2 * time.Second)
	if err != nil || hs.Session != 3 || !hs.Elevated || hs.PID != 42 || hs.User != `VDS\admin` {
		t.Fatalf("hello: %+v %v", hs, err)
	}
	res, data, err := c.Call(context.Background(), "echo", map[string]int{"a": 1}, []byte{0, 1, 2, 255})
	if err != nil {
		t.Fatal(err)
	}
	if string(res) != `{"a":1}` || !bytes.Equal(data, append([]byte("echo:"), 0, 1, 2, 255)) {
		t.Fatalf("yanıt: %s %v", res, data)
	}
}

func TestErrorsKeepStatus(t *testing.T) {
	c, stop := pair(t, func(ctx context.Context, op string, args json.RawMessage, data []byte) (json.RawMessage, []byte, error) {
		switch op {
		case "bad":
			return nil, nil, &proto.OpError{Status: http.StatusBadRequest, Msg: "kötü istek"}
		case "plain":
			return nil, nil, errors.New("düz hata")
		case "panic":
			panic("boom")
		}
		return json.RawMessage(`{}`), nil, nil
	})
	defer stop()
	_, _, err := c.Call(context.Background(), "bad", nil, nil)
	var oe *proto.OpError
	if !errors.As(err, &oe) || oe.Status != 400 || oe.Msg != "kötü istek" {
		t.Fatalf("bad: %v", err)
	}
	if _, _, err := c.Call(context.Background(), "plain", nil, nil); !errors.As(err, &oe) || oe.Status != 500 {
		t.Fatalf("plain: %v", err)
	}
	if _, _, err := c.Call(context.Background(), "panic", nil, nil); !errors.As(err, &oe) || oe.Status != 500 {
		t.Fatalf("panic: %v", err)
	}
	// the helper survives a panicking handler
	if _, _, err := c.Call(context.Background(), "ok", nil, nil); err != nil {
		t.Fatalf("panikten sonra: %v", err)
	}
}

func TestConcurrentAndLarge(t *testing.T) {
	c, stop := pair(t, func(ctx context.Context, op string, args json.RawMessage, data []byte) (json.RawMessage, []byte, error) {
		if op == "slow" {
			time.Sleep(150 * time.Millisecond)
		}
		return args, data, nil
	})
	defer stop()
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MiB
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			op := "fast"
			if i%5 == 0 {
				op = "slow"
			}
			payload := []byte(fmt.Sprintf("istek-%d", i))
			if i == 7 {
				payload = big
			}
			res, data, err := c.Call(context.Background(), op, map[string]int{"i": i}, payload)
			if err != nil {
				errs <- err
				return
			}
			if string(res) != fmt.Sprintf(`{"i":%d}`, i) || !bytes.Equal(data, payload) {
				errs <- fmt.Errorf("karışan yanıt i=%d: %s", i, res)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestCancelPropagates(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	c, stop := pair(t, func(ctx context.Context, op string, args json.RawMessage, data []byte) (json.RawMessage, []byte, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, nil, ctx.Err()
	})
	defer stop()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	if _, _, err := c.Call(ctx, "hang", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("beklenen iptal, gelen: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("iptal helper tarafına ulaşmadı")
	}
}

func TestHelperGoneFailsPending(t *testing.T) {
	reqR, reqW := io.Pipe()
	resR, resW := io.Pipe()
	c := NewConn(resR, reqW, reqW)
	go func() { // a helper that reads a request and then dies
		readFrame(reqR)
		resW.Close()
	}()
	_, _, err := c.Call(context.Background(), "x", nil, nil)
	var oe *proto.OpError
	if !errors.As(err, &oe) || oe.Status != 503 {
		t.Fatalf("beklenen 503, gelen: %v", err)
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("Done kapanmadı")
	}
	if _, _, err := c.Call(context.Background(), "y", nil, nil); err == nil {
		t.Fatal("kapalı bağlantıda çağrı başarılı")
	}
	if _, err := c.Hello(100 * time.Millisecond); err == nil {
		t.Fatal("hello gelmeden Hello başarılı")
	}
}

func TestServeStopsOnEOF(t *testing.T) {
	reqR, reqW := io.Pipe()
	resR, resW := io.Pipe()
	go io.Copy(io.Discard, resR)
	done := make(chan error, 1)
	go func() {
		done <- Serve(context.Background(), reqR, resW, func(context.Context, string, json.RawMessage, []byte) (json.RawMessage, []byte, error) {
			return nil, nil, nil
		}, proto.HelperStatus{})
	}()
	reqW.Close() // service went away -> helper must exit
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("EOF temiz çıkış olmalı: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("helper stdin kapanınca çıkmadı")
	}
}

func TestRejectsOversizedFrame(t *testing.T) {
	var buf bytes.Buffer
	buf.Write([]byte{0x7f, 0xff, 0xff, 0xff, 0, 0, 0, 0})
	if _, _, err := readFrame(&buf); err == nil {
		t.Fatal("aşırı büyük başlık kabul edildi")
	}
}
