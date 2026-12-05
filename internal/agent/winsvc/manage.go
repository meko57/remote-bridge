package winsvc

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"vdsbridge/internal/agent/execs"
)

// IsAdmin reports whether the current process runs elevated.
func IsAdmin() bool { return windows.GetCurrentProcessToken().IsElevated() }

// Info is a read-only description of the installed service.
type Info struct {
	Installed bool
	State     string // durdu | çalışıyor | …
	Running   bool
}

// Query reads the service state; it needs no administrator rights.
func Query(name string) (Info, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return Info{}, fmt.Errorf("servis yöneticisine bağlanılamadı: %w", err)
	}
	defer windows.CloseServiceHandle(scm)
	n, _ := windows.UTF16PtrFromString(name)
	h, err := windows.OpenService(scm, n, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		if err == windows.ERROR_SERVICE_DOES_NOT_EXIST {
			return Info{}, nil
		}
		return Info{}, err
	}
	defer windows.CloseServiceHandle(h)
	var ss windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(h, &ss); err != nil {
		return Info{Installed: true, State: "bilinmiyor"}, err
	}
	st := svc.State(ss.CurrentState)
	return Info{Installed: true, State: describeState(st), Running: st == svc.Running}, nil
}

// Install registers (or updates) the service so that it starts automatically as LocalSystem.
func Install(name, exe string, args []string, display, desc string) (updated bool, err error) {
	m, err := mgr.Connect()
	if err != nil {
		return false, fmt.Errorf("servis yöneticisine bağlanılamadı (yönetici olarak çalıştırın): %w", err)
	}
	defer m.Disconnect()
	if s, err := m.OpenService(name); err == nil {
		defer s.Close()
		cfg, err := s.Config()
		if err != nil {
			return true, err
		}
		cfg.BinaryPathName = binPath(exe, args)
		cfg.DisplayName, cfg.Description, cfg.StartType = display, desc, mgr.StartAutomatic
		if err := s.UpdateConfig(cfg); err != nil {
			return true, fmt.Errorf("servis güncellenemedi: %w", err)
		}
		setRecovery(s)
		return true, nil
	}
	s, err := m.CreateService(name, exe, mgr.Config{
		DisplayName: display, Description: desc, StartType: mgr.StartAutomatic,
	}, args...)
	if err != nil {
		return false, fmt.Errorf("servis oluşturulamadı: %w", err)
	}
	defer s.Close()
	setRecovery(s)
	return false, nil
}

func binPath(exe string, args []string) string {
	parts := []string{windows.EscapeArg(exe)}
	for _, a := range args {
		parts = append(parts, windows.EscapeArg(a))
	}
	return strings.Join(parts, " ")
}

func setRecovery(s *mgr.Service) {
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
	}, 86400)
}

// Remove deletes the service (stopping it first).
func Remove(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("servis yöneticisine bağlanılamadı (yönetici olarak çalıştırın): %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return nil // not installed
	}
	defer s.Close()
	_ = stopLocked(s, 30*time.Second)
	if err := s.Delete(); err != nil {
		return fmt.Errorf("servis silinemedi: %w", err)
	}
	return nil
}

func wait(s *mgr.Service, want svc.State, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("zaman aşımı: servis %q durumuna geçmedi (şu an: %s)", describeState(want), describeState(st.State))
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// Start starts the service and waits until it runs.
func Start(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("servis yöneticisine bağlanılamadı (yönetici olarak çalıştırın): %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("servis kurulu değil: %w", err)
	}
	defer s.Close()
	if st, err := s.Query(); err == nil && st.State == svc.Running {
		return nil
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("servis başlatılamadı: %w", err)
	}
	return wait(s, svc.Running, 30*time.Second)
}

func stopLocked(s *mgr.Service, timeout time.Duration) error {
	st, err := s.Query()
	if err != nil || st.State == svc.Stopped {
		return err
	}
	if st.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil {
			return err
		}
	}
	return wait(s, svc.Stopped, timeout)
}

// Stop stops the service and waits until it is down.
func Stop(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("servis yöneticisine bağlanılamadı (yönetici olarak çalıştırın): %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("servis kurulu değil: %w", err)
	}
	defer s.Close()
	return stopLocked(s, 40*time.Second)
}

// ---- firewall and ACL ----

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(execs.DecodeOutput(out, true)), err
}

// AllowFirewall (re)creates the inbound rule for the agent's port. remoteIPs, if given,
// restricts who may connect at the firewall.
func AllowFirewall(rule, exe string, port int, remoteIPs []string) error {
	_, _ = run("netsh", "advfirewall", "firewall", "delete", "rule", "name="+rule)
	args := []string{"advfirewall", "firewall", "add", "rule", "name=" + rule, "dir=in", "action=allow", "protocol=TCP",
		"localport=" + strconv.Itoa(port), "program=" + exe, "enable=yes", "profile=any"}
	if len(remoteIPs) > 0 {
		args = append(args, "remoteip="+strings.Join(remoteIPs, ","))
	}
	if out, err := run("netsh", args...); err != nil {
		return fmt.Errorf("güvenlik duvarı kuralı eklenemedi: %v: %s", err, out)
	}
	return nil
}

func RemoveFirewall(rule string) error {
	_, _ = run("netsh", "advfirewall", "firewall", "delete", "rule", "name="+rule)
	return nil
}

func FirewallRuleExists(rule string) bool {
	_, err := run("netsh", "advfirewall", "firewall", "show", "rule", "name="+rule)
	return err == nil
}

// SecureDir limits a directory to SYSTEM and Administrators (by well-known SID, so it works
// on any Windows language).
func SecureDir(dir string) error {
	out, err := run("icacls", dir, "/inheritance:r", "/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F")
	if err != nil {
		return fmt.Errorf("klasör izinleri ayarlanamadı: %v: %s", err, out)
	}
	return nil
}
