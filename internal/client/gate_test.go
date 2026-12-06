package client_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if !strings.Contains(err.Error(), "Canlı İzleyici") {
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
