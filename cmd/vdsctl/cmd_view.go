package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/client"
	"vdsbridge/internal/viewer"
	"vdsbridge/internal/winx"
)

const viewerTitle = "VdsBridge Canlı İzleyici"

// startViewerApp launches the live-view app as its own detached process (what the shortcuts do) and
// waits until it holds the app lock, so the caller can go on and use the VDS. Nothing happens when
// the app is already open.
func startViewerApp() error {
	home := client.ClientHome()
	if client.ViewerOpen(home) {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "view", "--gui")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	for i := 0; i < 80; i++ { // up to 20 s (the first start may be slow)
		if client.ViewerOpen(home) {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New("izleme uygulaması açılamadı (bir hata penceresi çıkmış olabilir)")
}

type viewFlags struct {
	server    string
	record    bool
	recDir    string
	fps       float64
	quality   string
	noOpen    bool
	port      int
	replayDir string
}

// cmdView opens the live view: a local window that shows the VDS screen, Claude's mouse cursor and
// what Claude does, with a Stop button. It only reads; it never sends mouse or keyboard input.
//
// The running view is also the "key" of the app gate (see client.AppGate): while it runs, Claude
// can reach the VDS; when its window is closed the process ends and the door closes again.
func cmdView(args []string) error {
	fs, srv := newFS("view")
	var f viewFlags
	fs.BoolVar(&f.record, "record", false, "açılır açılmaz oturumu kaydet (ekran görüntüleri ve işlem günlüğü bu PC'ye yazılır)")
	fs.StringVar(&f.recDir, "record-dir", "", "kayıt klasörü (varsayılan: istemci klasörü\\recordings)")
	fs.Float64Var(&f.fps, "fps", 3, "işlem sırasında saniyedeki en çok kare (0.5-10)")
	fs.StringVar(&f.quality, "quality", "mid", "görüntü kalitesi: low | mid | high")
	fs.BoolVar(&f.noOpen, "no-open", false, "pencere açma; yalnızca adresi yaz")
	fs.IntVar(&f.port, "port", 0, "yerel port (0 = rastgele)")
	fs.StringVar(&f.replayDir, "replay", "", "canlı izleme yerine bu kayıt klasörünü oynat")
	gui := fs.Bool("gui", false, "uygulama kipi (kısayollar bunu kullanır): konsol penceresi yok, hatalar kutuyla gösterilir, aynı anda tek pencere")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	f.server = *srv
	if !*gui {
		return runView(f, false)
	}
	winx.HideConsole()
	if err := runView(f, true); err != nil {
		winx.MessageBox(viewerTitle, err.Error(), true)
	}
	return nil
}

func runView(f viewFlags, gui bool) error {
	ctx, stop := ctxSignal()
	defer stop()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	opt := viewer.Options{FPS: f.fps, Quality: f.quality, Record: f.record, RecordDir: f.recDir}
	if f.replayDir != "" {
		if f.record {
			return errors.New("--replay ile --record birlikte kullanılamaz")
		}
		info, err := viewer.ReplayInfo(f.replayDir)
		if err != nil {
			return err
		}
		fmt.Println("Kayıt oynatılıyor:", info)
		opt.ReplayDir, opt.Name = f.replayDir, filepath.Base(f.replayDir)
	} else {
		c, name, err := open(f.server)
		if err != nil {
			return err
		}
		defer c.Close()
		opt.Client, opt.Name = c, name

		// From here on the app counts as open: Claude may use the VDS until this process ends.
		release, already, lerr := client.HoldViewerLock(client.ClientHome())
		if lerr != nil {
			return fmt.Errorf("uygulama kilidi alınamadı: %w", lerr)
		}
		defer release()
		if already && gui {
			winx.MessageBox(viewerTitle, "VdsBridge Canlı İzleyici zaten açık. Görev çubuğundaki pencereyi kullanın.", false)
			return nil
		}
		// fail early with a clear message when the agent cannot be reached at all
		pc, pcancel := context.WithTimeout(ctx, 15*time.Second)
		_, perr := c.Ping(pc)
		pcancel()
		if perr != nil && !client.IsCode(perr, "paused") {
			fmt.Fprintf(os.Stderr, "uyarı: %s şu an yanıt vermiyor (%v); pencere bağlanmayı denemeye devam edecek.\n", name, perr)
		}
	}
	if !f.noOpen {
		// the app lives exactly as long as its window
		opt.IdleExit, opt.StartGrace, opt.OnIdle = 20*time.Second, 2*time.Minute, cancel
	}

	v, err := viewer.New(opt)
	if err != nil {
		return err
	}
	ln, err := v.Listen(f.port)
	if err != nil {
		return err
	}

	var done <-chan struct{}
	if f.noOpen {
		fmt.Println("Adres (yalnızca bu PC'de, bu çalışma boyunca geçerli):")
		fmt.Println("  " + v.URL())
	} else {
		d, err := viewer.OpenWindow(runCtx, v.URL(), filepath.Join(client.ClientHome(), "viewer-profile"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "pencere açılamadı:", err)
			fmt.Println("Adresi elle açın:", v.URL())
			if gui {
				return fmt.Errorf("izleme penceresi açılamadı: %w\n\nEdge veya Chrome kurulu olmalı.", err)
			}
		} else {
			done = d
			fmt.Println("İzleme penceresi açıldı. Kapatınca bu komut da biter (ya da Ctrl+C).")
		}
	}
	if done != nil {
		go func() {
			select {
			case <-done:
				cancel()
			case <-runCtx.Done():
			}
		}()
	}
	if opt.Record {
		fmt.Println("Kayıt açık: ekran görüntüleri ve işlemler bu PC'ye yazılır; yazılan metinler kayda girmez.")
	}
	return v.Run(runCtx, ln)
}
