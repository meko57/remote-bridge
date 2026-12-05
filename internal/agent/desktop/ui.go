package desktop

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The clipboard needs a window that owns it. A message-only window lives on a dedicated,
// OS-thread-locked goroutine that also pumps its messages.

type uiTask struct {
	fn   func()
	done chan struct{}
}

var (
	uiCh     = make(chan uiTask)
	uiOnce   sync.Once
	uiHwnd   uintptr
	uiReady  = make(chan struct{})
	uiFailed bool
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

func startUI() {
	uiOnce.Do(func() {
		go uiLoop()
		select {
		case <-uiReady:
		case <-time.After(5 * time.Second):
			uiFailed = true
		}
	})
}

func uiLoop() {
	runtime.LockOSThread()
	cls, _ := windows.UTF16PtrFromString("VdsBridgeUI")
	hinst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	wc := wndClassEx{
		Size:      uint32(unsafe.Sizeof(wndClassEx{})),
		WndProc:   pDefWindowProc.Addr(),
		Instance:  hinst,
		ClassName: cls,
	}
	pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))
	const hwndMessage = ^uintptr(2) // (HWND)-3
	h, _, _ := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, hinst, 0)
	uiHwnd = h
	close(uiReady)
	var m msg
	for {
		select {
		case t := <-uiCh:
			t.fn()
			close(t.done)
		case <-time.After(100 * time.Millisecond):
		}
		for {
			r, _, _ := pPeekMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1) // PM_REMOVE
			if r == 0 {
				break
			}
			pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}
}

// onUI runs fn on the UI thread and waits for it.
func onUI(fn func()) error {
	startUI()
	if uiFailed || uiHwnd == 0 {
		return unavailable("pano penceresi oluşturulamadı")
	}
	t := uiTask{fn: fn, done: make(chan struct{})}
	select {
	case uiCh <- t:
	case <-time.After(10 * time.Second):
		return unavailable("UI iş parçacığı yanıt vermiyor")
	}
	select {
	case <-t.done:
		return nil
	case <-time.After(15 * time.Second):
		return unavailable("UI iş parçacığı zaman aşımı")
	}
}
