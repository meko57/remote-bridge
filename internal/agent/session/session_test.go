package session

import (
	"context"
	"errors"
	"io"
	"log"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/proto"
)

func TestPickSession(t *testing.T) {
	list := []proto.SessionEntry{
		{ID: 0, Station: "Services", State: "disconnected"},
		{ID: 1, Station: "Console", State: "active"},                      // logon screen, no user
		{ID: 2, Station: "RDP-Tcp#3", State: "disconnected", User: `H\a`}, // kopuk RDP
		{ID: 3, Station: "RDP-Tcp#4", State: "active", User: `H\b`},
		{ID: 65536, Station: "RDP-Tcp", State: "listen"},
	}
	if s, ok := PickSession(list, 0, 1); !ok || s.ID != 3 {
		t.Fatalf("bağlı oturum tercih edilmeli: %+v %v", s, ok)
	}
	if s, ok := PickSession(list, 2, 1); !ok || s.ID != 2 {
		t.Fatalf("mevcut yardımcının oturumu korunmalı: %+v %v", s, ok)
	}
	if _, ok := PickSession(list[:2], 0, 1); ok {
		t.Fatal("kullanıcısız oturum seçildi")
	}
	// console tie-break between two active sessions
	two := []proto.SessionEntry{
		{ID: 4, State: "active", User: `H\x`},
		{ID: 5, State: "active", User: `H\y`},
	}
	if s, _ := PickSession(two, 0, 5); s.ID != 5 {
		t.Fatalf("konsol oturumu öncelikli olmalı: %+v", s)
	}
	if _, ok := PickSession(nil, 0, 0); ok {
		t.Fatal("boş listeden seçim")
	}
}

func TestListSessionsIncludesOwn(t *testing.T) {
	list, err := ListSessions()
	if err != nil {
		t.Skipf("WTS kullanılamıyor: %v", err)
	}
	if len(list) == 0 {
		t.Fatal("hiç oturum yok")
	}
	var mine uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &mine); err != nil {
		t.Fatal(err)
	}
	s, ok := findSession(list, mine)
	if !ok {
		t.Fatalf("kendi oturumum (%d) listede yok: %+v", mine, list)
	}
	if s.State == "" || s.State == "unknown" {
		t.Fatalf("oturum durumu çözülemedi: %+v", s)
	}
	if st, _ := ConsoleSessionID(), 0; st == 0 {
		t.Log("konsol oturumu 0 döndü")
	}
}

// Without SYSTEM rights the helper cannot be started from here; the manager must report that
// as a clean, descriptive 503 instead of hanging or panicking, and must not hold a helper.
func TestManagerReportsLaunchFailure(t *testing.T) {
	list, err := ListSessions()
	if err != nil {
		t.Skip("WTS yok")
	}
	if _, ok := PickSession(list, 0, ConsoleSessionID()); !ok {
		t.Skip("bu makinede kullanıcı oturumu yok")
	}
	home := t.TempDir()
	m := NewManager(home, filepath.Join(home, "yok.exe"), log.New(io.Discard, "", 0))
	m.StatusFile = filepath.Join(home, "status.json")
	m.AutoAttach = func() bool { return false } // never touch the real session in a test
	err = m.Ensure(context.Background(), 0)
	var oe *proto.OpError
	if !errors.As(err, &oe) || oe.Status != 503 {
		t.Fatalf("beklenen 503, gelen: %v", err)
	}
	if st := m.Status(); st.Ready || st.Detail == "" {
		t.Fatalf("durum: %+v", st)
	}
	if _, _, err := m.Call(context.Background(), "ping", nil, nil); err == nil {
		t.Fatal("yardımcı yokken Call başarılı")
	}
	ctl := Control{M: m}
	if s := ctl.Status(); len(s.Sessions) == 0 || s.Helper.Ready {
		t.Fatalf("Control.Status: %+v", s)
	}
	m.Stop()
	if _, err := windows.UTF16PtrFromString(m.StatusFile); err != nil {
		t.Fatal(err)
	}
	// the failure is rate-limited, not retried in a tight loop
	m2 := NewManager(home, filepath.Join(home, "yok.exe"), log.New(io.Discard, "", 0))
	m2.AutoAttach = func() bool { return false }
	m2.reconcile(true)
	first := m2.nextTry
	m2.reconcile(false)
	if !m2.nextTry.Equal(first) || !m2.nextTry.After(time.Now()) {
		t.Fatalf("yeniden deneme beklemesi uygulanmadı: %v", m2.nextTry)
	}
}
