package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"vdsbridge/internal/proto"
	"vdsbridge/internal/winx"
)

type WakeOptions struct {
	NoRDP bool             // never start mstsc, only attach an existing session
	Wait  time.Duration    // budget for the whole RDP sign-in (default 120 s)
	Log   func(msg string) // optional progress sink
}

type WakeResult struct {
	Ready  bool                `json:"ready"`
	Steps  []string            `json:"steps"`
	Status proto.SessionStatus `json:"status"`
}

func (r *WakeResult) step(o WakeOptions, format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	r.Steps = append(r.Steps, s)
	if o.Log != nil {
		o.Log(s)
	}
}

// hasUserSession reports whether somebody is signed in (active or disconnected).
func hasUserSession(st proto.SessionStatus) bool {
	for _, s := range st.Sessions {
		if s.User == "" {
			continue
		}
		switch strings.ToLower(s.State) {
		case "active", "disconnected", "connected":
			return true
		}
	}
	return false
}

func hasRDPUserSession(st proto.SessionStatus) bool {
	for _, s := range st.Sessions {
		if s.User != "" && strings.HasPrefix(strings.ToLower(s.Station), "rdp-") && strings.EqualFold(s.State, "active") {
			return true
		}
	}
	return false
}

func poll(ctx context.Context, budget, every time.Duration, fn func() (bool, error)) (bool, error) {
	deadline := time.Now().Add(budget)
	for {
		ok, err := fn()
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(every):
		}
	}
}

func (c *Client) waitHelper(ctx context.Context, budget time.Duration, res *WakeResult) (bool, error) {
	return poll(ctx, budget, 1500*time.Millisecond, func() (bool, error) {
		st, err := c.SessionStatus(ctx)
		if err != nil {
			return false, err
		}
		res.Status = st
		return st.Helper.Ready, nil
	})
}

// Wake makes sure a desktop session with a running helper exists:
//  1. nothing to do if it is ready;
//  2. a disconnected/active user session is attached to the console (the agent does `tscon`);
//  3. otherwise mstsc signs in with the credentials Windows has saved for this VDS,
//     the agent moves that session to the console and the RDP window is closed.
//
// The password is never handled here: it stays in the Windows credential manager.
func (c *Client) Wake(ctx context.Context, o WakeOptions) (WakeResult, error) {
	var res WakeResult
	st, err := c.SessionStatus(ctx)
	if err != nil {
		return res, err
	}
	res.Status = st
	if st.Helper.Ready {
		res.Ready = true
		res.step(o, "masaüstü oturumu zaten hazır")
		return res, nil
	}
	if hasUserSession(st) {
		res.step(o, "oturum var ama masaüstü yardımcısı hazır değil; konsola bağlanıyor")
		if _, err := c.AttachConsole(ctx); err != nil {
			res.step(o, "konsola bağlama başarısız: %v", err)
		} else if ok, err := c.waitHelper(ctx, 30*time.Second, &res); err != nil {
			return res, err
		} else if ok {
			res.Ready = true
			res.step(o, "oturum konsola bağlandı, masaüstü hazır")
			return res, nil
		}
	}
	if o.NoRDP {
		return res, errors.New("masaüstü oturumu hazırlanamadı (RDP ile oturum açma kapalı)")
	}
	if hasUserSession(res.Status) && !hasRDPUserSession(res.Status) {
		// a console/other session exists but the helper still is not up: signing in again would not help
		return res, fmt.Errorf("oturum açık ama masaüstü yardımcısı başlamadı: %s", res.Status.Helper.Detail)
	}
	return c.wakeViaRDP(ctx, o, res)
}

// RDPTarget is the address and port of the VDS's Remote Desktop.
func (c *Client) RDPTarget() (string, int) {
	host := c.P.RDPHost
	if host == "" {
		host = c.Host()
	}
	port := c.P.RDPPort
	if port == 0 {
		port = 3389
	}
	return host, port
}

// SavedCredentialExists checks the Windows credential manager for a TERMSRV entry.
func SavedCredentialExists(host string) bool {
	cmd := exec.Command("cmdkey", "/list")
	winx.NoWindow(cmd) // the app has no console; cmdkey must not flash one
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(out)), "termsrv/"+strings.ToLower(host))
}

// SaveCredentials runs `cmdkey /add:TERMSRV/<host> /user:<user> /pass` so Windows asks for the
// password itself, in this terminal. The password never passes through this program.
func SaveCredentials(host, user string) error {
	cmd := exec.Command("cmdkey", "/add:TERMSRV/"+host, "/user:"+user, "/pass")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func (c *Client) wakeViaRDP(ctx context.Context, o WakeOptions, res WakeResult) (WakeResult, error) {
	host, port := c.RDPTarget()
	if !SavedCredentialExists(host) {
		return res, fmt.Errorf("Windows Kimlik Bilgileri Yöneticisi'nde TERMSRV/%s için kayıtlı kimlik bilgisi yok. "+
			"Bir kez kendiniz kaydedin: VdsBridge'de Ayarlar > bu VDS > \"RDP girişi\" ile açılan Windows penceresinde "+
			"giriş yaparken \"Kimlik bilgilerimi anımsa\" işaretleyin (parola VdsBridge'e uğramaz)", host)
	}
	if o.Wait <= 0 {
		o.Wait = 120 * time.Second
	}
	rdp, err := os.CreateTemp("", "vdsbridge-wake-*.rdp")
	if err != nil {
		return res, err
	}
	defer os.Remove(rdp.Name())
	// no username/password here: mstsc takes them from the credential manager
	lines := []string{
		"full address:s:" + host + ":" + strconv.Itoa(port),
		"prompt for credentials:i:0",
		"screen mode id:i:1",
		"desktopwidth:i:1920",
		"desktopheight:i:1080",
		"session bpp:i:32",
		"smart sizing:i:1",
		"autoreconnection enabled:i:0",
		"audiomode:i:2",
		"redirectclipboard:i:0",
		"redirectprinters:i:0",
		"authentication level:i:2",
	}
	rdp.WriteString(strings.Join(lines, "\r\n") + "\r\n")
	rdp.Close()

	res.step(o, "oturum yok; mstsc ile %s:%d'e kayıtlı kimlik bilgisiyle bağlanılıyor", host, port)
	cmd := exec.Command("mstsc.exe", rdp.Name())
	if err := cmd.Start(); err != nil {
		return res, fmt.Errorf("mstsc başlatılamadı: %w", err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	defer func() {
		select {
		case <-done:
		default:
			cmd.Process.Kill()
		}
	}()

	ok, err := poll(ctx, o.Wait, 2*time.Second, func() (bool, error) {
		select {
		case <-done:
			return false, errors.New("mstsc kapandı (kimlik bilgisi reddedildi, sertifika uyarısı veya bağlantı hatası olabilir; mstsc ile bir kez elle bağlanıp \"bu bilgisayar için tekrar sorma\" işaretleyin)")
		default:
		}
		st, err := c.SessionStatus(ctx)
		if err != nil {
			return false, nil // the agent may be briefly busy while the session starts
		}
		res.Status = st
		return hasRDPUserSession(st) || st.Helper.Ready, nil
	})
	if err != nil {
		return res, err
	}
	if !ok {
		return res, fmt.Errorf("RDP oturumu %s içinde açılmadı", o.Wait)
	}
	res.step(o, "RDP oturumu açıldı; konsola bağlanıyor")
	if _, err := c.AttachConsole(ctx); err != nil {
		return res, fmt.Errorf("oturum konsola bağlanamadı: %w", err)
	}
	ready, err := c.waitHelper(ctx, 40*time.Second, &res)
	if err != nil {
		return res, err
	}
	// the RDP client lost its session when it moved to the console; close the leftover window
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cmd.Process.Kill()
	}
	if !ready {
		return res, fmt.Errorf("oturum konsola alındı ama masaüstü yardımcısı hazır olmadı: %s", res.Status.Helper.Detail)
	}
	res.Ready = true
	res.step(o, "masaüstü hazır")
	return res, nil
}
