package client_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vdsbridge/internal/client"
)

func TestGateSetting(t *testing.T) {
	t.Setenv("VDS_GATE", "")
	home := t.TempDir()
	if !client.GateEnabled(home) {
		t.Fatal("without any setting the gate must be on")
	}
	if err := client.SetGate(home, false); err != nil {
		t.Fatal(err)
	}
	if client.GateEnabled(home) {
		t.Fatal("SetGate(false) was not honoured")
	}
	if err := client.SetGate(home, true); err != nil {
		t.Fatal(err)
	}
	if !client.GateEnabled(home) {
		t.Fatal("SetGate(true) was not honoured")
	}

	// an unreadable settings file must never open the door
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte("{kaputt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !client.GateEnabled(home) {
		t.Fatal("a corrupt settings file switched the gate off")
	}

	// the environment switch (tests, headless machines) wins over the file
	for _, v := range []string{"0", "off", "FALSE", "no"} {
		t.Setenv("VDS_GATE", v)
		if client.GateEnabled(home) {
			t.Fatalf("VDS_GATE=%s should switch the gate off", v)
		}
	}
	t.Setenv("VDS_GATE", "1")
	if !client.GateEnabled(home) {
		t.Fatal("VDS_GATE=1 should leave the gate on")
	}
}

func TestViewerLock(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	if client.ViewerOpen(a) {
		t.Fatal("nothing holds the lock yet")
	}
	release, already, err := client.HoldViewerLock(a)
	if err != nil || already {
		t.Fatalf("HoldViewerLock: already=%v err=%v", already, err)
	}
	if !client.ViewerOpen(a) {
		t.Fatal("the lock is held but the viewer is reported closed")
	}
	if client.ViewerOpen(b) {
		t.Fatal("another client home must not see this lock")
	}
	// a second instance learns that the app is already open
	release2, already2, err := client.HoldViewerLock(a)
	if err != nil || !already2 {
		t.Fatalf("second HoldViewerLock: already=%v err=%v", already2, err)
	}
	release2()
	if !client.ViewerOpen(a) {
		t.Fatal("the first instance's lock was lost when the second one released")
	}
	release()
	if client.ViewerOpen(a) {
		t.Fatal("the lock survived its release")
	}
}

func TestAppGateBlocksUntilViewerOpens(t *testing.T) {
	t.Setenv("VDS_GATE", "")
	e := start(t)
	e.store.Gate = client.AppGate(e.store.Dir)
	c := e.paired(t)
	ctx := context.Background()

	// viewer closed: refused with a clear code, in Turkish for the user
	_, err := c.Ping(ctx)
	if !client.IsCode(err, client.CodeAppClosed) {
		t.Fatalf("closed app: want %s, got %v", client.CodeAppClosed, err)
	}
	if !strings.Contains(err.Error(), "VdsBridge") {
		t.Fatalf("the message must tell the user which app to open: %v", err)
	}
	if _, err := c.SessionStatus(ctx); !client.IsCode(err, client.CodeAppClosed) {
		t.Fatalf("every call is gated, got %v", err)
	}

	// the app itself is never locked out (it is what opens the door)
	c.Source = "viewer"
	if _, err := c.Ping(ctx); err != nil {
		t.Fatalf("the viewer must always get through: %v", err)
	}
	c.Source = "mcp"

	// app open: the same client works
	release, _, err := client.HoldViewerLock(e.store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ping(ctx); err != nil {
		t.Fatalf("app open, call refused: %v", err)
	}

	// app closed again: the door closes again, on the very next call
	release()
	if _, err := c.Ping(ctx); !client.IsCode(err, client.CodeAppClosed) {
		t.Fatalf("after closing the app: want %s, got %v", client.CodeAppClosed, err)
	}

	// the user may lift the lock on purpose
	if err := client.SetGate(e.store.Dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ping(ctx); err != nil {
		t.Fatalf("gate off, call refused: %v", err)
	}
}

// Uploads must obey the gate like every other call: with the app closed nothing may reach the VDS.
func TestUploadObeysAppGate(t *testing.T) {
	e := start(t)
	c := e.paired(t)
	c.Close()
	refuse := true
	var asked int
	e.store.Gate = func(string) error {
		asked++
		if refuse {
			return &client.APIError{Code: client.CodeAppClosed, Msg: "kapalı"}
		}
		return nil
	}
	c, err := e.store.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Source = "mcp"
	src := filepath.Join(t.TempDir(), "a.bin")
	if err := os.WriteFile(src, pattern(1000), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "sub", "a.bin")
	t0 := time.Now()
	_, err = c.Upload(context.Background(), src, dst, client.TransferOpts{})
	if !client.IsCode(err, client.CodeAppClosed) {
		t.Fatalf("app_closed bekleniyordu: %v", err)
	}
	if time.Since(t0) > time.Second {
		t.Fatal("kapalı kapı boşuna yeniden denendi")
	}
	if _, err := os.Stat(filepath.Dir(dst)); !os.IsNotExist(err) {
		t.Fatal("uygulama kapalıyken VDS'e dosya yazıldı")
	}
	refuse = false
	if _, err := c.Upload(context.Background(), src, dst, client.TransferOpts{}); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(e.home, "logs", "audit.log"))
	for _, ln := range strings.Split(string(log), "\n") {
		if strings.Contains(ln, "/v1/fs/upload") && !strings.Contains(ln, `"source":"mcp"`) {
			t.Fatalf("yüklemenin kaynağı denetim günlüğünde yok: %s", ln)
		}
	}
}
