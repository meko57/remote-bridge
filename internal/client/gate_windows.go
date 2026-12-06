package client

import (
	"errors"

	"golang.org/x/sys/windows"
)

// ViewerOpen reports whether the live-view app of this client home is running. The app holds a
// named mutex while it lives, so a crash or kill releases it at once (no stale lock files).
func ViewerOpen(home string) bool {
	name, err := windows.UTF16PtrFromString(viewerMutexName(home))
	if err != nil {
		return false
	}
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if err != nil {
		return false
	}
	windows.CloseHandle(h)
	return true
}

// HoldViewerLock marks the live-view app as open until release is called (or the process ends).
// already is true when another instance of the app holds it as well.
func HoldViewerLock(home string) (release func(), already bool, err error) {
	name, err := windows.UTF16PtrFromString(viewerMutexName(home))
	if err != nil {
		return nil, false, err
	}
	h, cerr := windows.CreateMutex(nil, false, name)
	if h == 0 {
		return nil, false, cerr
	}
	return func() { windows.CloseHandle(h) }, errors.Is(cerr, windows.ERROR_ALREADY_EXISTS), nil
}
