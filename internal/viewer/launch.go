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

// windowArgs are the browser options besides the address and the profile. The window only ever shows
// our own local page, so browser parts that such a page cannot use (extensions, their background
// pages, sync, a spare renderer, ...) are left out: that halves the memory. The sandbox and the
// browser's security features stay as they are.
var windowArgs = []string{
	"--window-size=1440,900", "--no-first-run", "--no-default-browser-check", "--disable-sync",
	"--disable-extensions", "--disable-component-extensions-with-background-pages",
	"--disable-background-networking", "--disable-default-apps",
	"--disable-features=Translate,msEdgeSidebar,SpareRendererForSitePerProcess,msEdgeSearchIndexer,OptimizationHints,MediaRouter,DialMediaRouteProvider",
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
		cmd := exec.Command(exe, append([]string{"--app=" + url, "--user-data-dir=" + profileDir}, windowArgs...)...)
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
