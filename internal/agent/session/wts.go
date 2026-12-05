// Package session manages the helper process in the user's desktop session: finding the
// session, starting the helper there (service mode), re-attaching disconnected RDP sessions to
// the console, and exposing it as a Backend.
package session

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/agent/execs"
	"vdsbridge/internal/proto"
)

var wtsapi32 = windows.NewLazySystemDLL("wtsapi32.dll")
var pWTSQuerySessionInformation = wtsapi32.NewProc("WTSQuerySessionInformationW")

const (
	wtsUserName   = 5
	wtsDomainName = 7
)

// NoSession is the session id WTSGetActiveConsoleSessionId returns when there is none.
const NoSession = 0xFFFFFFFF

func stateName(s uint32) string {
	switch s {
	case windows.WTSActive:
		return "active"
	case windows.WTSConnected:
		return "connected"
	case windows.WTSConnectQuery:
		return "connectquery"
	case windows.WTSShadow:
		return "shadow"
	case windows.WTSDisconnected:
		return "disconnected"
	case windows.WTSIdle:
		return "idle"
	case windows.WTSListen:
		return "listen"
	case windows.WTSReset:
		return "reset"
	case windows.WTSDown:
		return "down"
	case windows.WTSInit:
		return "init"
	}
	return "unknown"
}

func sessionString(sid, class uint32) string {
	var buf *uint16
	var n uint32
	r, _, _ := pWTSQuerySessionInformation.Call(0, uintptr(sid), uintptr(class), uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 || buf == nil {
		return ""
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buf)))
	return windows.UTF16PtrToString(buf)
}

// ListSessions enumerates the terminal sessions of this machine.
func ListSessions() ([]proto.SessionEntry, error) {
	var info *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &info, &count); err != nil {
		return nil, fmt.Errorf("WTSEnumerateSessions: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(info)))
	out := make([]proto.SessionEntry, 0, count)
	for _, s := range unsafe.Slice(info, count) {
		e := proto.SessionEntry{ID: s.SessionID, Station: windows.UTF16PtrToString(s.WindowStationName), State: stateName(s.State)}
		if user := sessionString(s.SessionID, wtsUserName); user != "" {
			if dom := sessionString(s.SessionID, wtsDomainName); dom != "" {
				e.User = dom + `\` + user
			} else {
				e.User = user
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// ConsoleSessionID is the session currently attached to the physical/virtual console.
func ConsoleSessionID() uint32 { return windows.WTSGetActiveConsoleSessionId() }

func usable(s proto.SessionEntry) bool {
	if s.ID == 0 || s.User == "" {
		return false
	}
	return s.State == "active" || s.State == "connected" || s.State == "disconnected"
}

// PickSession chooses the session the helper should serve: an interactive user session,
// preferring the current one, then connected over disconnected, then the console session.
func PickSession(list []proto.SessionEntry, prefer, console uint32) (proto.SessionEntry, bool) {
	best, bestScore, found := proto.SessionEntry{}, -1, false
	for _, s := range list {
		if !usable(s) {
			continue
		}
		score := 0
		switch s.State {
		case "active":
			score = 30
		case "connected":
			score = 20
		case "disconnected":
			score = 10
		}
		if s.ID == console {
			score += 5
		}
		if prefer != 0 && s.ID == prefer {
			score += 100
		}
		if score > bestScore {
			best, bestScore, found = s, score, true
		}
	}
	return best, found
}

// UserMatches reports whether a session's account ("HOST\name", as WTS reports it) is the
// wanted one. A bare name or ".\name" matches that name under any domain (on a VDS: the local
// account); "HOST\name" must match both parts. Case does not matter. An empty want matches everyone.
func UserMatches(sessionUser, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	split := func(s string) (dom, name string) {
		if i := strings.LastIndexByte(s, '\\'); i >= 0 {
			return s[:i], s[i+1:]
		}
		return "", s
	}
	wd, wn := split(want)
	sd, sn := split(sessionUser)
	if sn == "" || !strings.EqualFold(sn, wn) {
		return false
	}
	return wd == "" || wd == "." || strings.EqualFold(wd, sd)
}

// FilterUser keeps only the sessions of the given account (all of them when want is empty).
func FilterUser(list []proto.SessionEntry, want string) []proto.SessionEntry {
	if strings.TrimSpace(want) == "" {
		return list
	}
	var out []proto.SessionEntry
	for _, s := range list {
		if UserMatches(s.User, want) {
			out = append(out, s)
		}
	}
	return out
}

func findSession(list []proto.SessionEntry, id uint32) (proto.SessionEntry, bool) {
	for _, s := range list {
		if s.ID == id {
			return s, true
		}
	}
	return proto.SessionEntry{}, false
}

// AttachToConsole moves a disconnected session to the console so that it keeps rendering
// (a disconnected RDP session has no display surface and screenshots come out black).
func AttachToConsole(id uint32) error {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(root, "System32", "tscon.exe"), strconv.Itoa(int(id)), "/dest:console")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("tscon %d /dest:console başarısız: %v: %s", id, err, strings.TrimSpace(execs.DecodeOutput(out, true)))
	}
	return nil
}
