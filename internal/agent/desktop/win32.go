// Package desktop implements screen capture, mouse/keyboard input, clipboard and window
// control for the interactive session the process runs in (the helper, or `vdsagent run`).
package desktop

import (
	"net/http"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/proto"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")

	pGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	pGetCursorPos       = user32.NewProc("GetCursorPos")
	pSetCursorPos       = user32.NewProc("SetCursorPos")
	pGetDC              = user32.NewProc("GetDC")
	pReleaseDC          = user32.NewProc("ReleaseDC")
	pEnumDisplayMonitor = user32.NewProc("EnumDisplayMonitors")
	pGetMonitorInfo     = user32.NewProc("GetMonitorInfoW")
	pSendInput          = user32.NewProc("SendInput")
	pMapVirtualKey      = user32.NewProc("MapVirtualKeyW")
	pVkKeyScan          = user32.NewProc("VkKeyScanW")
	pOpenInputDesktop   = user32.NewProc("OpenInputDesktop")
	pCloseDesktop       = user32.NewProc("CloseDesktop")
	pGetUserObjectInfo  = user32.NewProc("GetUserObjectInformationW")
	pGetThreadDesktop   = user32.NewProc("GetThreadDesktop")
	pSetDpiContext      = user32.NewProc("SetProcessDpiAwarenessContext")
	pGetDpiForSystem    = user32.NewProc("GetDpiForSystem")
	pGetCursorInfo      = user32.NewProc("GetCursorInfo")
	pGetIconInfo        = user32.NewProc("GetIconInfo")
	pDrawIconEx         = user32.NewProc("DrawIconEx")
	pEnumWindows        = user32.NewProc("EnumWindows")
	pIsWindowVisible    = user32.NewProc("IsWindowVisible")
	pGetWindowTextW     = user32.NewProc("GetWindowTextW")
	pGetWindowTextLen   = user32.NewProc("GetWindowTextLengthW")
	pGetWindowThreadPID = user32.NewProc("GetWindowThreadProcessId")
	pGetWindowRect      = user32.NewProc("GetWindowRect")
	pIsIconic           = user32.NewProc("IsIconic")
	pGetForegroundWnd   = user32.NewProc("GetForegroundWindow")
	pSetForegroundWnd   = user32.NewProc("SetForegroundWindow")
	pShowWindow         = user32.NewProc("ShowWindow")
	pPostMessage        = user32.NewProc("PostMessageW")
	pGetWindow          = user32.NewProc("GetWindow")
	pIsWindow           = user32.NewProc("IsWindow")
	pAttachThreadInput  = user32.NewProc("AttachThreadInput")
	pBringWindowToTop   = user32.NewProc("BringWindowToTop")
	pOpenClipboard      = user32.NewProc("OpenClipboard")
	pCloseClipboard     = user32.NewProc("CloseClipboard")
	pEmptyClipboard     = user32.NewProc("EmptyClipboard")
	pGetClipboardData   = user32.NewProc("GetClipboardData")
	pSetClipboardData   = user32.NewProc("SetClipboardData")
	pIsClipboardFormat  = user32.NewProc("IsClipboardFormatAvailable")
	pRegisterClassEx    = user32.NewProc("RegisterClassExW")
	pCreateWindowEx     = user32.NewProc("CreateWindowExW")
	pDefWindowProc      = user32.NewProc("DefWindowProcW")
	pPeekMessage        = user32.NewProc("PeekMessageW")
	pDispatchMessage    = user32.NewProc("DispatchMessageW")

	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pDeleteDC           = gdi32.NewProc("DeleteDC")
	pBitBlt             = gdi32.NewProc("BitBlt")
	pStretchBlt         = gdi32.NewProc("StretchBlt")
	pSetStretchBltMode  = gdi32.NewProc("SetStretchBltMode")
	pSetBrushOrgEx      = gdi32.NewProc("SetBrushOrgEx")
	pGdiFlush           = gdi32.NewProc("GdiFlush")

	pGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	pGlobalLock   = kernel32.NewProc("GlobalLock")
	pGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	pGlobalSize   = kernel32.NewProc("GlobalSize")
	pGlobalFree   = kernel32.NewProc("GlobalFree")

	pDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

type point struct{ X, Y int32 }
type rect struct{ Left, Top, Right, Bottom int32 }

func (r rect) w() int { return int(r.Right - r.Left) }
func (r rect) h() int { return int(r.Bottom - r.Top) }

func badRequest(msg string) error { return &proto.OpError{Status: http.StatusBadRequest, Msg: msg} }
func unavailable(msg string) error {
	return &proto.OpError{Status: http.StatusServiceUnavailable, Msg: msg}
}

var dpiOnce sync.Once

// InitProcess makes the process DPI aware (so capture and input use physical pixels) and
// starts the UI thread used for clipboard access. Safe to call more than once.
func InitProcess() {
	dpiOnce.Do(func() {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
		if pSetDpiContext.Find() == nil {
			minus4 := ^uintptr(3)
			pSetDpiContext.Call(minus4)
		}
		startUI()
	})
}

func metric(i int) int {
	r, _, _ := pGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

func cursorPos() (int, int) {
	var p point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	return int(p.X), int(p.Y)
}

// inputDesktop returns the name of the desktop currently receiving input and whether it is
// reachable. On the lock screen / UAC prompt the input desktop is "Winlogon" (not reachable
// for a normal user process).
func inputDesktop() (name string, ok bool) {
	const desktopSwitch = 0x0100
	h, _, _ := pOpenInputDesktop.Call(0, 0, desktopSwitch)
	if h == 0 {
		return "Winlogon", false
	}
	defer pCloseDesktop.Call(h)
	return desktopName(h), true
}

func threadDesktopName() string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	tid := windows.GetCurrentThreadId()
	h, _, _ := pGetThreadDesktop.Call(uintptr(tid))
	if h == 0 {
		return ""
	}
	return desktopName(h)
}

func desktopName(h uintptr) string {
	const uoiName = 2
	buf := make([]uint16, 256)
	var need uint32
	r, _, _ := pGetUserObjectInfo.Call(h, uoiName, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&need)))
	if r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}
