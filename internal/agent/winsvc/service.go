// Package winsvc runs the agent as a Windows service and manages its installation:
// service registration, the firewall rule and the ACL on the state directory.
package winsvc

import (
	"context"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// IsService reports whether this process was started by the service control manager.
func IsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

// Body is the service's work; it must return soon after ctx is cancelled.
type Body func(ctx context.Context) error

// Run hands control to the SCM and runs body until the service is stopped.
// onSession (optional) receives session change notifications (logon, logoff, connect, disconnect…).
func Run(name string, body Body, onSession func(event, sid uint32)) error {
	return svc.Run(name, &handler{body: body, onSession: onSession})
}

type handler struct {
	body      Body
	onSession func(event, sid uint32)
}

// ptrOf converts the address the SCM passed in EventData into a pointer.
func ptrOf(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func (h *handler) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange
	s <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.body(ctx) }()
	s <- svc.Status{State: svc.Running, Accepts: accepted}
	for {
		select {
		case err := <-done:
			s <- svc.Status{State: svc.StopPending}
			if err != nil {
				return true, 1 // service-specific exit code; the reason is in the agent log
			}
			return false, 0
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				s <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				s <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case <-done:
				case <-time.After(25 * time.Second):
				}
				return false, 0
			case svc.SessionChange:
				if h.onSession != nil && c.EventData != 0 {
					sn := (*windows.WTSSESSION_NOTIFICATION)(ptrOf(c.EventData))
					h.onSession(c.EventType, sn.SessionID)
				}
			}
		}
	}
}

func describeState(st svc.State) string {
	switch st {
	case svc.Stopped:
		return "durdu"
	case svc.StartPending:
		return "başlıyor"
	case svc.StopPending:
		return "duruyor"
	case svc.Running:
		return "çalışıyor"
	case svc.ContinuePending:
		return "devam ediyor"
	case svc.PausePending:
		return "duraklatılıyor"
	case svc.Paused:
		return "duraklatıldı"
	}
	return fmt.Sprintf("bilinmiyor(%d)", st)
}
