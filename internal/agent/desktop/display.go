package desktop

import (
	"sync"
	"syscall"
	"unsafe"

	"vdsbridge/internal/proto"
)

type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
}

var (
	monMu   sync.Mutex
	monList []proto.MonitorInfo
	monCB   = syscall.NewCallback(func(hMon, hdc, lprc, lparam uintptr) uintptr {
		mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
		r, _, _ := pGetMonitorInfo.Call(hMon, uintptr(unsafe.Pointer(&mi)))
		if r != 0 {
			monList = append(monList, proto.MonitorInfo{
				X: int(mi.Monitor.Left), Y: int(mi.Monitor.Top), W: mi.Monitor.w(), H: mi.Monitor.h(),
				Primary: mi.Flags&1 != 0,
			})
		}
		return 1
	})
)

func monitors() []proto.MonitorInfo {
	monMu.Lock()
	defer monMu.Unlock()
	monList = nil
	pEnumDisplayMonitor.Call(0, 0, monCB, 0)
	out := append([]proto.MonitorInfo(nil), monList...)
	for i := range out {
		out[i].Index = i + 1
	}
	return out
}

// Display describes the virtual screen, the monitors and the cursor.
func Display() proto.DisplayInfo {
	InitProcess()
	d := proto.DisplayInfo{
		Virtual: proto.MonitorInfo{
			X: metric(76), Y: metric(77), W: metric(78), H: metric(79), Primary: true,
		},
		Monitors: monitors(),
	}
	d.CursorX, d.CursorY = cursorPos()
	if name, ok := inputDesktop(); ok {
		d.Desktop = name
	} else {
		d.Desktop = "Winlogon (kilit ekranı / UAC — kontrol edilemez)"
	}
	if r, _, _ := pGetDpiForSystem.Call(); r != 0 {
		d.DPI = int(r)
	}
	if d.Virtual.W == 0 || d.Virtual.H == 0 {
		// no desktop attached (e.g. session disconnected without console attach)
		if len(d.Monitors) > 0 {
			d.Virtual = d.Monitors[0]
		}
	}
	return d
}
