package desktop

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/proto"
)

var (
	winMu   sync.Mutex
	winList []proto.WindowInfo
	winFG   uintptr
	winCB   = syscall.NewCallback(func(hwnd, lparam uintptr) uintptr {
		if r, _, _ := pIsWindowVisible.Call(hwnd); r == 0 {
			return 1
		}
		if owner, _, _ := pGetWindow.Call(hwnd, 4); owner != 0 { // GW_OWNER
			return 1
		}
		var cloaked uint32
		if pDwmGetWindowAttribute.Find() == nil {
			pDwmGetWindowAttribute.Call(hwnd, 14, uintptr(unsafe.Pointer(&cloaked)), 4) // DWMWA_CLOAKED
			if cloaked != 0 {
				return 1
			}
		}
		n, _, _ := pGetWindowTextLen.Call(hwnd)
		if n == 0 {
			return 1
		}
		buf := make([]uint16, n+1)
		pGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		title := windows.UTF16ToString(buf)
		if title == "" {
			return 1
		}
		var rc rect
		pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
		var pid uint32
		pGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		min, _, _ := pIsIconic.Call(hwnd)
		winList = append(winList, proto.WindowInfo{
			HWND: uint64(hwnd), Title: title, PID: pid, X: int(rc.Left), Y: int(rc.Top), W: rc.w(), H: rc.h(),
			Minimized: min != 0, Foreground: hwnd == winFG,
		})
		return 1
	})
)

// Windows lists visible top-level windows with a title (foreground first).
func Windows() []proto.WindowInfo {
	InitProcess()
	winMu.Lock()
	defer winMu.Unlock()
	winList = nil
	winFG, _, _ = pGetForegroundWnd.Call()
	pEnumWindows.Call(winCB, 0)
	out := append([]proto.WindowInfo(nil), winList...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Foreground && !out[j].Foreground })
	return out
}

// WindowAction applies focus|close|minimize|maximize|restore to a window handle.
func WindowAction(req proto.WindowActionRequest) error {
	InitProcess()
	h := uintptr(req.HWND)
	if r, _, _ := pIsWindow.Call(h); r == 0 {
		return &proto.OpError{Status: 404, Msg: fmt.Sprintf("pencere bulunamadı: %d", req.HWND)}
	}
	switch strings.ToLower(req.Action) {
	case "focus":
		if r, _, _ := pIsIconic.Call(h); r != 0 {
			pShowWindow.Call(h, 9) // SW_RESTORE
		}
		focusWindow(h)
		time.Sleep(100 * time.Millisecond)
		if fg, _, _ := pGetForegroundWnd.Call(); fg != h {
			return unavailable("pencere öne getirilemedi (Windows ön plan kilidi); önce küçültüp geri yüklemeyi veya tıklamayı deneyin")
		}
		return nil
	case "close":
		pPostMessage.Call(h, 0x0010, 0, 0) // WM_CLOSE
		return nil
	case "minimize":
		pShowWindow.Call(h, 6)
		return nil
	case "maximize":
		pShowWindow.Call(h, 3)
		return nil
	case "restore":
		pShowWindow.Call(h, 9)
		return nil
	}
	return badRequest("action: focus | close | minimize | maximize | restore")
}

// focusWindow works around the foreground lock by attaching to the foreground thread's input.
func focusWindow(h uintptr) {
	fg, _, _ := pGetForegroundWnd.Call()
	var fgThread, myThread uint32
	if fg != 0 {
		t, _, _ := pGetWindowThreadPID.Call(fg, 0)
		fgThread = uint32(t)
	}
	myThread = windows.GetCurrentThreadId()
	attached := false
	if fgThread != 0 && fgThread != myThread {
		r, _, _ := pAttachThreadInput.Call(uintptr(myThread), uintptr(fgThread), 1)
		attached = r != 0
	}
	pBringWindowToTop.Call(h)
	pSetForegroundWnd.Call(h)
	if attached {
		pAttachThreadInput.Call(uintptr(myThread), uintptr(fgThread), 0)
	}
}
