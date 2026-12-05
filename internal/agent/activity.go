package agent

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"vdsbridge/internal/proto"
)

// Feed is the agent's in-memory activity feed: a ring of recent API activity that a viewer reads
// with long polling. It never touches the disk (the audit log is the durable record) and holds
// no screen contents, file contents or clipboard text.
type Feed struct {
	mu    sync.Mutex
	epoch string
	seq   uint64
	cap   int
	items []proto.Activity
	wake  chan struct{}
	ids   atomic.Uint64
}

func NewFeed(capacity int) *Feed {
	if capacity < 16 {
		capacity = 16
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	return &Feed{epoch: hex.EncodeToString(b[:]), cap: capacity, wake: make(chan struct{})}
}

// NextID returns a fresh request id (a "start" entry and its "end" entry share it).
func (f *Feed) NextID() uint64 { return f.ids.Add(1) }

// Add appends an entry, stamps its sequence number and time, and wakes all waiting pollers.
func (f *Feed) Add(a proto.Activity) proto.Activity {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	a.Seq = f.seq
	if a.Time == "" {
		a.Time = time.Now().Format(time.RFC3339Nano)
	}
	f.items = append(f.items, a)
	if len(f.items) > f.cap+f.cap/4 {
		f.items = append([]proto.Activity(nil), f.items[len(f.items)-f.cap:]...)
	}
	close(f.wake)
	f.wake = make(chan struct{})
	return a
}

// Since returns the entries after sequence number `after` of the given epoch. reset is true when
// the caller's position cannot be honoured (agent restarted, or it fell behind the ring): then
// every retained entry is returned. wait is closed when something new is added.
func (f *Feed) Since(epoch string, after uint64) (items []proto.Activity, last uint64, reset bool, curEpoch string, wait <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if (epoch != "" && epoch != f.epoch) || after > f.seq {
		reset, after = true, 0
	}
	if n := len(f.items); n > 0 && f.items[0].Seq > after+1 && after != 0 {
		reset, after = true, 0
	}
	for _, it := range f.items {
		if it.Seq > after {
			items = append(items, it)
		}
	}
	return items, f.seq, reset, f.epoch, f.wake
}

// Epoch identifies this agent run.
func (f *Feed) Epoch() string { return f.epoch }

// shortText limits typed text shown in the feed.
func shortText(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

// feedActions copies input actions for the feed, shortening typed text.
func feedActions(in []proto.InputAction) []proto.InputAction {
	out := make([]proto.InputAction, len(in))
	copy(out, in)
	for i := range out {
		out[i].Text = shortText(out[i].Text, 120)
	}
	return out
}

// kindOf maps an API path to the activity kind shown in the viewer ("" = not shown).
func kindOf(path string) string {
	switch path {
	case "/v1/exec":
		return "exec"
	case "/v1/jobs":
		return "job"
	case "/v1/desktop/screenshot":
		return "screenshot"
	case "/v1/desktop/input":
		return "input"
	case "/v1/desktop/windows":
		return "window"
	case "/v1/desktop/clipboard":
		return "clipboard"
	case "/v1/session/attach-console":
		return "session"
	}
	if len(path) > 8 && path[:8] == "/v1/fs/" {
		return "file"
	}
	return ""
}
