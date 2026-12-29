// Package memx gives memory back to Windows when the program has gone quiet. Screen captures and
// transfers need tens of MB for a moment, and Go would otherwise keep them for minutes.
package memx

import (
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const (
	quiet  = 15 * time.Second // release after this long without work
	atMost = time.Minute      // and this long after the first work, however busy it still is
)

var (
	mu    sync.Mutex
	timer *time.Timer
	since time.Time // first Touch after the last release
)

// Touch notes that memory-hungry work was done. Unused memory is released once that has stopped.
func Touch() {
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	if timer == nil {
		since = now
		timer = time.AfterFunc(quiet, release)
		return
	}
	timer.Reset(min(quiet, max(0, since.Add(atMost).Sub(now))))
}

func release() {
	mu.Lock()
	timer = nil
	mu.Unlock()
	runtime.GC() // buffers in a sync.Pool survive one collection; FreeOSMemory runs the second
	debug.FreeOSMemory()
	// Drop resident pages that nothing uses, above all a 32 MB scratch buffer of Go's FIPS mode (which
	// is never on here) that becomes resident when something reads through the process's memory. Pages
	// that are still needed come back by themselves without touching the disk.
	_ = windows.SetProcessWorkingSetSizeEx(windows.CurrentProcess(), ^uintptr(0), ^uintptr(0), 0)
}
