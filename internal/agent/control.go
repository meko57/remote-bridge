package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"vdsbridge/internal/proto"
)

// ErrPaused is the cancellation cause of calls interrupted by the pause switch.
var ErrPaused = errors.New("paused")

// ControlPath is the pause switch file. `vdsagent pause|resume` edit it too; a running agent
// notices within half a second.
func ControlPath(home string) string { return filepath.Join(home, "control.json") }

// WriteControl stores the pause state atomically.
func WriteControl(home string, st proto.ControlState) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	tmp := ControlPath(home) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, ControlPath(home))
}

// ReadControl loads the pause state. A missing file means "not paused". An unreadable file
// fails closed: the agent stays paused until `vdsagent resume` rewrites it.
func ReadControl(home string) proto.ControlState {
	b, err := os.ReadFile(ControlPath(home))
	if err != nil {
		return proto.ControlState{}
	}
	var st proto.ControlState
	if err := json.Unmarshal(b, &st); err != nil {
		return proto.ControlState{Paused: true, Reason: "control.json okunamadı; 'vdsagent resume' ile açın", By: "agent"}
	}
	return st
}

// Control is the pause switch plus the registry of calls in flight, which a pause cancels.
// A paused agent is a guardrail against a misbehaving AI agent, not a security boundary
// against a holder of a valid client certificate (see docs/GUVENLIK.md).
type Control struct {
	home     string
	mu       sync.Mutex
	st       proto.ControlState
	mtime    time.Time
	size     int64
	nextID   uint64
	inflight map[uint64]context.CancelCauseFunc
	onChange func(proto.ControlState)
}

func NewControl(home string, onChange func(proto.ControlState)) *Control {
	c := &Control{home: home, inflight: map[uint64]context.CancelCauseFunc{}, onChange: onChange}
	c.st = ReadControl(home)
	if fi, err := os.Stat(ControlPath(home)); err == nil {
		c.mtime, c.size = fi.ModTime(), fi.Size()
	}
	return c
}

// State returns the current state, picking up edits made to the file by another process.
func (c *Control) State() proto.ControlState {
	c.refresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

func (c *Control) refresh() {
	fi, err := os.Stat(ControlPath(c.home))
	c.mu.Lock()
	var mtime time.Time
	var size int64
	if err == nil {
		mtime, size = fi.ModTime(), fi.Size()
	}
	if mtime.Equal(c.mtime) && size == c.size {
		c.mu.Unlock()
		return
	}
	c.mtime, c.size = mtime, size
	next := ReadControl(c.home)
	changed := c.apply(next)
	cb := c.onChange
	c.mu.Unlock()
	if changed && cb != nil {
		cb(next)
	}
}

// apply stores next as the current state (c.mu held). Pausing cancels the calls in flight.
func (c *Control) apply(next proto.ControlState) bool {
	if next.Paused && next.Since == "" {
		next.Since = time.Now().Format(time.RFC3339)
	}
	if next.Paused == c.st.Paused && next.Reason == c.st.Reason && next.By == c.st.By {
		return false
	}
	c.st = next
	if next.Paused {
		for id, cancel := range c.inflight {
			cancel(ErrPaused)
			delete(c.inflight, id)
		}
	}
	return true
}

// Set changes the switch (viewer button, API) and persists it.
func (c *Control) Set(paused bool, reason, by string) (proto.ControlState, error) {
	next := proto.ControlState{Paused: paused}
	if paused {
		next.Reason, next.By, next.Since = reason, by, time.Now().Format(time.RFC3339)
	}
	if err := WriteControl(c.home, next); err != nil {
		return c.State(), err
	}
	c.mu.Lock()
	if fi, err := os.Stat(ControlPath(c.home)); err == nil {
		c.mtime, c.size = fi.ModTime(), fi.Size()
	}
	changed := c.apply(next)
	st, cb := c.st, c.onChange
	c.mu.Unlock()
	if changed && cb != nil {
		cb(st)
	}
	return st, nil
}

// Enter registers a call. It fails with ErrPaused while paused; otherwise the returned context
// is cancelled with cause ErrPaused when the switch is turned on, and release must be called
// when the call ends.
func (c *Control) Enter(parent context.Context) (context.Context, func(), error) {
	c.refresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Paused {
		return nil, nil, ErrPaused
	}
	ctx, cancel := context.WithCancelCause(parent)
	c.nextID++
	id := c.nextID
	c.inflight[id] = cancel
	return ctx, func() {
		c.mu.Lock()
		delete(c.inflight, id)
		c.mu.Unlock()
		cancel(nil)
	}, nil
}

// Watch notices edits of control.json (vdsagent pause|resume) while the server runs.
func (c *Control) Watch(ctx context.Context) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.refresh()
		}
	}
}

// pauseExempt lists what still works while paused: status reads, the pause switch itself and
// the viewer's passive screen reads.
func pauseExempt(method, path, source string) bool {
	switch path {
	case "/v1/ping", "/v1/info", "/v1/session/status", "/v1/activity", "/v1/control":
		return true
	case "/v1/desktop/screenshot", "/v1/desktop/display":
		return method == "GET" && source == "viewer"
	}
	return false
}

func pausedMessage(st proto.ControlState) string {
	m := "Claude'un bu VDS'e erişimi kullanıcı tarafından durduruldu"
	if st.By != "" {
		m += " (" + st.By + ")"
	}
	if st.Reason != "" {
		m += ": " + st.Reason
	}
	return m + ". Kullanıcı görüntüleyiciden 'Devam et' diyene kadar işlem yapılmaz; tekrar denemeyin, kullanıcıya haber verin."
}
