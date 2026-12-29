package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"vdsbridge/internal/client"
	"vdsbridge/internal/memx"
	"vdsbridge/internal/viewer"
	"vdsbridge/internal/winx"
)

// app is one run of the VdsBridge window. It holds the app lock (so that Claude may use the VDS,
// see client.AppGate) exactly as long as the window is open, and implements viewer.Panel, the
// setup and settings side of the window (panel.go).
type app struct {
	home   string
	store  *client.Store
	view   *viewer.Viewer
	cancel context.CancelFunc // closes the app

	mu       sync.Mutex
	relaunch bool // start the installed copy once this one has closed
	purge    bool // delete the client home once this one has closed (uninstall)
}

// pickProfile chooses the VDS shown when the app starts ("" = none paired).
func pickProfile(profiles []client.Profile, def string) string {
	for _, p := range profiles {
		if p.Name == def {
			return def
		}
	}
	if len(profiles) > 0 {
		return profiles[0].Name
	}
	return ""
}

// runApp opens the VdsBridge window and returns when it has been closed. setup forces the setup
// page; otherwise the installed app with a paired VDS opens on the live view.
func runApp(setup bool) error {
	home := client.ClientHome()
	// From here on the app counts as open: Claude may use the VDS until this window is closed.
	release, already, err := client.HoldViewerLock(home)
	if err != nil {
		return fmt.Errorf("uygulama kilidi alınamadı: %w", err)
	}
	var once sync.Once
	unlock := func() { once.Do(release) }
	defer unlock()
	if already {
		msg := "VdsBridge zaten açık. Görev çubuğundaki pencereyi kullanın."
		if setup && !runningInstalled() { // the one-line installer while the app is open
			msg = "VdsBridge şu an açık. Güncellemek için önce açık pencereyi kapatın, sonra kurulum komutunu yeniden çalıştırın."
		}
		winx.MessageBox(appTitle, msg, false)
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &app{home: home, store: store(), cancel: cancel}

	// tests: write the window's address to this file instead of opening a window
	urlFile := os.Getenv("VDSBRIDGE_URL_FILE")

	opt := viewer.Options{Panel: a}
	if urlFile == "" {
		// the app lives exactly as long as its window
		opt.IdleExit, opt.StartGrace, opt.OnIdle = 20*time.Second, 2*time.Minute, cancel
	}
	profiles, def, err := a.store.List()
	if err != nil {
		return fmt.Errorf("eşleşme listesi okunamadı: %w", err)
	}
	if name := pickProfile(profiles, def); name != "" {
		// a profile that cannot be opened is still listed (and testable) on the settings page
		if c, err := a.store.Open(name); err == nil {
			opt.Client, opt.Name = c, name
		}
	}

	v, err := viewer.New(opt)
	if err != nil {
		return err
	}
	a.view = v
	memx.Touch() // give back what starting up needed
	ln, err := v.Listen(0)
	if err != nil {
		return err
	}
	url := v.URL()
	if setup || opt.Client == nil || !runningInstalled() {
		url = v.SetupURL()
	}

	var window <-chan struct{}
	if urlFile != "" {
		if err := os.WriteFile(urlFile, []byte(url), 0o600); err != nil {
			return err
		}
	} else {
		window, err = viewer.OpenWindow(ctx, url, filepath.Join(home, "viewer-profile"))
		if err != nil {
			return fmt.Errorf("pencere açılamadı (Microsoft Edge veya Google Chrome gerekir): %w", err)
		}
	}
	if window != nil {
		opened := time.Now()
		go func() {
			select {
			case <-window:
				// A browser that hands its window to another process ends at once; then the page's
				// own connection (IdleExit) decides when the app has been closed.
				if time.Since(opened) > 5*time.Second {
					cancel()
				}
			case <-ctx.Done():
			}
		}()
	}

	if err := v.Run(ctx, ln); err != nil {
		return err
	}
	if window != nil {
		select {
		case <-window:
		case <-time.After(5 * time.Second):
		}
	}
	unlock() // access ends here, before anything else happens
	a.finish()
	return nil
}

// finish does what can only be done after the window is gone.
func (a *app) finish() {
	a.mu.Lock()
	relaunch, purge := a.relaunch, a.purge
	a.mu.Unlock()
	if !relaunch && !purge {
		return
	}
	time.Sleep(700 * time.Millisecond) // let the window's helper processes let go of their files
	if purge {
		var err error
		for i := 0; i < 20; i++ {
			if err = os.RemoveAll(a.home); err == nil {
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
		winx.MessageBox(appTitle, "Eşleşme klasörü tam silinemedi; elle silebilirsiniz:\n"+a.home+"\n\n"+err.Error(), true)
		return
	}
	if err := startDetached(installedExe()); err != nil {
		winx.MessageBox(appTitle, "Kurulu uygulama başlatılamadı: "+err.Error()+"\n\nBaşlat menüsünden \"VdsBridge\"i açın.", true)
	}
}

// startDetached starts a program of our own that outlives this process.
func startDetached(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	winx.Detached(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// runReplay plays a recording in a window of its own. It never talks to a VDS and holds no app lock.
func runReplay(dir string) error {
	if _, err := viewer.ReplayInfo(dir); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	v, err := viewer.New(viewer.Options{ReplayDir: dir, Name: filepath.Base(dir),
		IdleExit: 10 * time.Second, StartGrace: 2 * time.Minute, OnIdle: cancel})
	if err != nil {
		return err
	}
	ln, err := v.Listen(0)
	if err != nil {
		return err
	}
	if _, err := viewer.OpenWindow(ctx, v.URL(), filepath.Join(client.ClientHome(), "replay-profile")); err != nil {
		return err
	}
	return v.Run(ctx, ln)
}
