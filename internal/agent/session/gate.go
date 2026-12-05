package session

import (
	"sync"
	"time"

	"vdsbridge/internal/proto"
)

// attachGrace is how long a session must stay disconnected, with no connect event, before the
// agent moves it to the console.
//
// Why: when the user opens Remote Desktop while the agent has the session on the console, Windows
// first detaches the console ("disconnected", reason 5 = replaced by another connection) and a
// second or two later reconnects the session to the new RDP client. Moving the session back to
// the console in that window (tscon) kicks the user out again, and the user sees "another
// connection" and can never get in. A session the user really left stays disconnected.
const attachGrace = 8 * time.Second

// WTS session notification codes (WTS_CONSOLE_CONNECT … WTS_SESSION_UNLOCK).
const (
	evConsoleConnect = 1
	evRemoteConnect  = 3
	evSessionLogon   = 5
	evSessionUnlock  = 8
)

// attachGate decides when a disconnected session may be attached to the console.
type attachGate struct {
	mu    sync.Mutex
	grace time.Duration
	since map[uint32]time.Time // first moment the session was seen disconnected
	conn  map[uint32]time.Time // last event that says someone is (re)connecting to it
}

func newAttachGate(grace time.Duration) *attachGate {
	return &attachGate{grace: grace, since: map[uint32]time.Time{}, conn: map[uint32]time.Time{}}
}

// note records a session notification.
func (g *attachGate) note(event, sid uint32, now time.Time) {
	switch event {
	case evConsoleConnect, evRemoteConnect, evSessionLogon, evSessionUnlock:
		g.mu.Lock()
		g.conn[sid] = now
		g.mu.Unlock()
	}
}

// ready reports whether the session may be moved to the console now. wait is how long to hold
// off otherwise (0 when the session is not disconnected at all).
func (g *attachGate) ready(s proto.SessionEntry, now time.Time) (ok bool, wait time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s.State != "disconnected" {
		delete(g.since, s.ID)
		return false, 0
	}
	first, seen := g.since[s.ID]
	if !seen {
		first = now
		g.since[s.ID] = first
	}
	due := first.Add(g.grace)
	if c, ok := g.conn[s.ID]; ok && c.Add(g.grace).After(due) {
		due = c.Add(g.grace)
	}
	if now.Before(due) {
		return false, due.Sub(now)
	}
	return true, 0
}

// attached forgets the session after it was moved, so the next disconnect gets a fresh grace.
func (g *attachGate) attached(sid uint32) {
	g.mu.Lock()
	delete(g.since, sid)
	g.mu.Unlock()
}
