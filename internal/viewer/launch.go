package viewer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
)

// Browsers that can show the viewer as an application window (no tabs, no address bar).
func appBrowsers() []string {
	var out []string
	for _, base := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LocalAppData")} {
		if base == "" {
			continue
		}
		out = append(out,
			filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
		)
	}
	return out
}

// OpenWindow starts Edge (or Chrome) in application mode on url, with its own profile folder so
// that closing the window ends the process. The returned channel is closed when the window is
// gone. When no such browser exists, the default browser opens the page and the channel is nil.
func OpenWindow(ctx context.Context, url, profileDir string) (<-chan struct{}, error) {
	for _, exe := range appBrowsers() {
		if _, err := os.Stat(exe); err != nil {
			continue
		}
		if err := os.MkdirAll(profileDir, 0o700); err != nil {
			return nil, err
		}
		cmd := exec.Command(exe, "--app="+url, "--user-data-dir="+profileDir, "--window-size=1440,900",
			"--no-first-run", "--no-default-browser-check", "--disable-features=Translate,msEdgeSidebar", "--disable-sync")
		if err := cmd.Start(); err != nil {
			continue
		}
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		go func() {
			select {
			case <-ctx.Done():
				_ = cmd.Process.Kill()
			case <-done:
			}
		}()
		return done, nil
	}
	if err := exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start(); err != nil {
		return nil, errors.New("tarayıcı açılamadı; adresi elle açın: " + url)
	}
	return nil, nil
}
