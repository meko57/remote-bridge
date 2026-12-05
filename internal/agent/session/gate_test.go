package session

import (
	"testing"
	"time"

	"vdsbridge/internal/proto"
)

func disc(id uint32) proto.SessionEntry {
	return proto.SessionEntry{ID: id, State: "disconnected", User: `H\a`}
}
func act(id uint32) proto.SessionEntry {
	return proto.SessionEntry{ID: id, State: "active", User: `H\a`}
}

// The user closed Remote Desktop: the session stays disconnected, so it is attached once the
// grace period is over (and not before).
func TestGateAttachesAfterRealDisconnect(t *testing.T) {
	g := newAttachGate(8 * time.Second)
	t0 := time.Now()
	if ok, wait := g.ready(disc(2), t0); ok || wait != 8*time.Second {
		t.Fatalf("a fresh disconnect must wait the full grace: ok=%v wait=%v", ok, wait)
	}
	if ok, wait := g.ready(disc(2), t0.Add(5*time.Second)); ok || wait != 3*time.Second {
		t.Fatalf("still inside the grace: ok=%v wait=%v", ok, wait)
	}
	if ok, _ := g.ready(disc(2), t0.Add(8*time.Second)); !ok {
		t.Fatal("grace is over, the session must be attached")
	}
}

// The incident: the user opens Remote Desktop while the agent holds the session on the console.
// Windows disconnects the console first and reconnects the session to the RDP client about a
// second later. The agent must not tscon in between.
func TestGateDoesNotFightAReconnectingUser(t *testing.T) {
	g := newAttachGate(8 * time.Second)
	t0 := time.Now()
	g.ready(disc(2), t0) // console disconnect noticed
	g.note(evRemoteConnect, 2, t0.Add(1100*time.Millisecond))
	if ok, _ := g.ready(act(2), t0.Add(1500*time.Millisecond)); ok {
		t.Fatal("an active session is never attached")
	}
	// the RDP client drops again a moment later: the clock starts over from that moment
	t1 := t0.Add(20 * time.Second)
	if ok, wait := g.ready(disc(2), t1); ok || wait != 8*time.Second {
		t.Fatalf("a new disconnect gets a fresh grace: ok=%v wait=%v", ok, wait)
	}
}

// A connect event during the grace period (the user is signing in again) pushes the deadline out.
func TestGateConnectEventExtendsGrace(t *testing.T) {
	g := newAttachGate(8 * time.Second)
	t0 := time.Now()
	g.ready(disc(2), t0)
	g.note(evSessionUnlock, 2, t0.Add(6*time.Second))
	if ok, _ := g.ready(disc(2), t0.Add(9*time.Second)); ok {
		t.Fatal("a connect event 3 s ago must hold the attach back")
	}
	if ok, _ := g.ready(disc(2), t0.Add(14*time.Second)); !ok {
		t.Fatal("8 s after the last connect event the session is attached")
	}
	// events that do not mean "someone is connecting" change nothing
	g2 := newAttachGate(8 * time.Second)
	g2.ready(disc(3), t0)
	g2.note(4 /* remote disconnect */, 3, t0.Add(7*time.Second))
	if ok, _ := g2.ready(disc(3), t0.Add(8*time.Second)); !ok {
		t.Fatal("a disconnect event must not delay the attach")
	}
}

// Sessions are tracked independently, and attached() starts a fresh grace.
func TestGatePerSessionAndAfterAttach(t *testing.T) {
	g := newAttachGate(8 * time.Second)
	t0 := time.Now()
	g.ready(disc(2), t0)
	if ok, _ := g.ready(disc(5), t0.Add(8*time.Second)); ok {
		t.Fatal("session 5 was first seen just now")
	}
	if ok, _ := g.ready(disc(2), t0.Add(8*time.Second)); !ok {
		t.Fatal("session 2 is due")
	}
	g.attached(2)
	if ok, _ := g.ready(disc(2), t0.Add(9*time.Second)); ok {
		t.Fatal("after an attach the next disconnect waits again")
	}
}
