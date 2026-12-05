package session

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vdsbridge/internal/proto"
)

// Manager keeps one helper alive in the user's interactive session and implements the
// agent's Backend. It is the service-mode counterpart of ops.Local.
type Manager struct {
	Home string
	Exe  string
	Log  *log.Logger
	// AutoAttach reports whether disconnected sessions should be moved to the console.
	AutoAttach func() bool
	// Elevated reports whether the helper should run with the full administrator token.
	Elevated func() bool
	// AgentUser returns the dedicated Windows account for the agent ("" = none): only that
	// account's session is served and attached to the console, other users' sessions are left alone.
	AgentUser func() string
	// StatusFile, when set, receives a JSON snapshot whenever the state changes.
	StatusFile string

	mu      sync.Mutex
	hp      *helperProc
	lastErr string

	startMu    sync.Mutex
	failures   int
	nextTry    time.Time
	lastAttach time.Time
	lastWrite  string
	stopped    bool

	gate    *attachGate // holds tscon back while the user may be reconnecting
	recheck atomic.Bool // a delayed Kick is already scheduled

	kick chan struct{}
}

func NewManager(home, exe string, logger *log.Logger) *Manager {
	if logger == nil {
		logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	return &Manager{
		Home: home, Exe: exe, Log: logger,
		AutoAttach: func() bool { return true },
		Elevated:   func() bool { return true },
		gate:       newAttachGate(attachGrace),
		kick:       make(chan struct{}, 1),
	}
}

func (m *Manager) current() *helperProc {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hp
}

func (m *Manager) setErr(format string, a ...any) {
	m.mu.Lock()
	m.lastErr = fmt.Sprintf(format, a...)
	m.mu.Unlock()
}

// Kick asks the background loop to look at the sessions right away.
func (m *Manager) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// OnSessionChange is called by the service control handler (logon, logoff, connect, disconnect…).
func (m *Manager) OnSessionChange(event, sid uint32) {
	m.Log.Printf("oturum olayı: tür=%d oturum=%d", event, sid)
	m.gate.note(event, sid, time.Now())
	m.Kick()
}

// Run keeps the helper reconciled with the session state until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	m.reconcile(true)
	for {
		select {
		case <-ctx.Done():
			m.Stop()
			return
		case <-m.kick:
			time.Sleep(500 * time.Millisecond) // let the session settle
			m.reconcile(true)
		case <-t.C:
			m.reconcile(false)
		}
	}
}

// Stop shuts the helper down.
func (m *Manager) Stop() {
	m.startMu.Lock()
	m.stopped = true
	m.startMu.Unlock()
	m.mu.Lock()
	hp := m.hp
	m.hp = nil
	m.mu.Unlock()
	if hp != nil {
		hp.stop()
	}
	m.writeStatus()
}

func (m *Manager) noSessionMsg() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastErr != "" {
		return m.lastErr
	}
	return "masaüstü oturumu yok"
}

// ---- agent.Backend ----

func (m *Manager) Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error) {
	hp := m.current()
	if hp == nil {
		return nil, nil, &proto.OpError{Status: http.StatusServiceUnavailable, Msg: m.noSessionMsg()}
	}
	return hp.conn.Call(ctx, op, args, data)
}

func (m *Manager) Status() proto.HelperStatus {
	if hp := m.current(); hp != nil {
		return hp.hello
	}
	return proto.HelperStatus{Mode: "helper", Ready: false, Detail: m.noSessionMsg()}
}

// Ensure makes sure a helper is running in a displayed session, waiting up to wait.
func (m *Manager) Ensure(ctx context.Context, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		m.reconcile(true)
		if m.current() != nil {
			return nil
		}
		if time.Now().After(deadline) {
			return &proto.OpError{Status: http.StatusServiceUnavailable, Msg: m.noSessionMsg()}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// ---- reconcile ----

func (m *Manager) reconcile(force bool) {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.stopped {
		return
	}
	hp := m.current()
	if hp == nil && !force && time.Now().Before(m.nextTry) {
		return
	}
	all, err := ListSessions()
	if err != nil {
		m.setErr("oturumlar listelenemedi: %v", err)
		m.writeStatusLocked(nil, 0)
		return
	}
	console := ConsoleSessionID()
	// With a dedicated agent account the agent only ever looks at (and moves) that account's
	// sessions; everything below decides on `list`, while the status file shows `all`.
	agentUser := m.agentUser()
	list := FilterUser(all, agentUser)

	if hp != nil && agentUser != "" {
		if s, ok := findSession(list, hp.session); !ok || !UserMatches(s.User, agentUser) {
			m.Log.Printf("agent_user=%s: oturum %d bu hesaba ait değil, yardımcı bırakılıyor", agentUser, hp.session)
			m.mu.Lock()
			if m.hp == hp {
				m.hp = nil
			}
			m.mu.Unlock()
			hp.stop()
			hp = nil
		}
	}

	if hp != nil {
		// the helper is alive: only make sure its session keeps a display surface
		if s, ok := findSession(list, hp.session); ok && s.State == "disconnected" {
			m.maybeAttachLocked(s)
		}
		m.writeStatusLocked(all, console)
		return
	}

	target, ok := PickSession(list, 0, console)
	if !ok {
		if agentUser != "" {
			m.setErr("no desktop session for the agent account %q yet: the user must sign in once with Remote Desktop as %s and close the window (the session then moves to the console)", agentUser, agentUser)
		} else {
			m.setErr("henüz kullanıcı oturumu yok: Uzak Masaüstü ile oturum açın veya vds_wake çalıştırın")
		}
		m.writeStatusLocked(all, console)
		return
	}
	if target.State == "disconnected" {
		if m.maybeAttachLocked(target) {
			time.Sleep(800 * time.Millisecond)
		}
	}
	elevated := true
	if m.Elevated != nil {
		elevated = m.Elevated()
	}
	log2 := filepath.Join(m.Home, "logs", "helper.log")
	nh, err := launchHelper(target.ID, m.Exe, m.Home, elevated, log2)
	if err != nil {
		m.failures++
		back := time.Duration(1<<min(m.failures, 5)) * 2 * time.Second
		m.nextTry = time.Now().Add(min(back, time.Minute))
		m.setErr("yardımcı başlatılamadı (oturum %d, %s): %v", target.ID, target.User, err)
		m.Log.Printf("%s", m.noSessionMsg())
		m.writeStatusLocked(all, console)
		return
	}
	m.failures = 0
	m.mu.Lock()
	m.hp = nh
	m.lastErr = ""
	m.mu.Unlock()
	m.Log.Printf("yardımcı başladı: oturum=%d kullanıcı=%s pid=%d yükseltilmiş=%v", target.ID, target.User, nh.pid, nh.hello.Elevated)
	go m.watch(nh)
	m.writeStatusLocked(all, console)
}

// agentUser is the configured dedicated account ("" = serve whichever session fits best).
func (m *Manager) agentUser() string {
	if m.AgentUser == nil {
		return ""
	}
	return strings.TrimSpace(m.AgentUser())
}

// maybeAttachLocked moves a disconnected session to the console once it has stayed
// disconnected for attachGrace without anyone reconnecting to it (see gate.go). Otherwise it
// arranges another look when the wait is over.
func (m *Manager) maybeAttachLocked(s proto.SessionEntry) bool {
	if !m.AutoAttach() {
		return false
	}
	ok, wait := m.gate.ready(s, time.Now())
	if !ok {
		if wait > 0 && m.recheck.CompareAndSwap(false, true) {
			time.AfterFunc(wait+300*time.Millisecond, func() {
				m.recheck.Store(false)
				m.Kick()
			})
		}
		return false
	}
	if m.attachLocked(s.ID) {
		m.gate.attached(s.ID)
		return true
	}
	return false
}

func (m *Manager) attachLocked(id uint32) bool {
	if time.Since(m.lastAttach) < 20*time.Second {
		return false
	}
	m.lastAttach = time.Now()
	if err := AttachToConsole(id); err != nil {
		m.Log.Printf("konsola bağlama başarısız: %v", err)
		m.setErr("%v", err)
		return false
	}
	m.Log.Printf("oturum %d konsola bağlandı", id)
	return true
}

func (m *Manager) watch(hp *helperProc) {
	<-hp.conn.Done()
	hp.stop()
	m.mu.Lock()
	if m.hp == hp {
		m.hp = nil
		m.lastErr = "oturum yardımcısı kapandı (oturum kapatılmış olabilir)"
	}
	m.mu.Unlock()
	m.Log.Printf("yardımcı kapandı: oturum=%d", hp.session)
	m.startMu.Lock()
	m.nextTry = time.Now().Add(time.Second)
	m.startMu.Unlock()
	m.writeStatus()
	m.Kick()
}

// ---- session control (agent.SessionControl) ----

// Control adapts the manager to agent.SessionControl.
type Control struct{ M *Manager }

func (c Control) Status() proto.SessionStatus {
	list, _ := ListSessions()
	return proto.SessionStatus{Helper: c.M.Status(), Sessions: list, Console: ConsoleSessionID()}
}

// AttachConsole moves the session being served (or the best disconnected one) to the console.
func (c Control) AttachConsole() error {
	m := c.M
	m.startMu.Lock()
	defer m.startMu.Unlock()
	all, err := ListSessions()
	if err != nil {
		return err
	}
	user := m.agentUser()
	list := FilterUser(all, user)
	var prefer uint32
	if hp := m.current(); hp != nil {
		prefer = hp.session
	}
	s, ok := PickSession(list, prefer, ConsoleSessionID())
	if !ok {
		if user != "" {
			return fmt.Errorf("agent account %q has no session yet: sign in once with Remote Desktop as %s and close the window", user, user)
		}
		return fmt.Errorf("bağlanacak kullanıcı oturumu yok (önce Uzak Masaüstü ile oturum açın)")
	}
	if s.State != "disconnected" {
		return nil // already displayed
	}
	if err := AttachToConsole(s.ID); err != nil {
		return err
	}
	m.lastAttach = time.Now()
	m.gate.attached(s.ID)
	return nil
}

// ---- status.json ----

func (m *Manager) writeStatus() {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	list, _ := ListSessions()
	m.writeStatusLocked(list, ConsoleSessionID())
}

// Snapshot is what the service writes to status.json for `vdsagent status|doctor`.
type Snapshot struct {
	PID      int                  `json:"pid"`
	Helper   proto.HelperStatus   `json:"helper"`
	Error    string               `json:"last_error,omitempty"`
	Sessions []proto.SessionEntry `json:"sessions"`
	Console  uint32               `json:"console_session"`
	Updated  string               `json:"updated"`
}

// ReadSnapshot loads status.json.
func ReadSnapshot(path string) (Snapshot, error) {
	var s Snapshot
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func (m *Manager) writeStatusLocked(list []proto.SessionEntry, console uint32) {
	if m.StatusFile == "" {
		return
	}
	st := Snapshot{PID: os.Getpid(), Helper: m.Status(), Sessions: list, Console: console}
	m.mu.Lock()
	st.Error = m.lastErr
	m.mu.Unlock()
	st.Updated = ""
	b, _ := json.Marshal(st) // compare without the timestamp so idle ticks do not rewrite the file
	if string(b) == m.lastWrite {
		return
	}
	m.lastWrite = string(b)
	st.Updated = time.Now().Format(time.RFC3339)
	b, _ = json.MarshalIndent(st, "", "  ")
	tmp := m.StatusFile + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, m.StatusFile)
	}
}
