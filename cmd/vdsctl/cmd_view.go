package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"vdsbridge/internal/client"
	"vdsbridge/internal/viewer"
)

// cmdView opens the live view: a local window that shows the VDS screen, Claude's mouse cursor and
// what Claude does, with a Stop button. It only reads; it never sends mouse or keyboard input.
func cmdView(args []string) error {
	fs, srv := newFS("view")
	record := fs.Bool("record", false, "açılır açılmaz oturumu kaydet (ekran görüntüleri ve işlem günlüğü bu PC'ye yazılır)")
	recDir := fs.String("record-dir", "", "kayıt klasörü (varsayılan: istemci klasörü\\recordings)")
	fps := fs.Float64("fps", 3, "işlem sırasında saniyedeki en çok kare (0.5-10)")
	quality := fs.String("quality", "mid", "görüntü kalitesi: low | mid | high")
	noOpen := fs.Bool("no-open", false, "pencere açma; yalnızca adresi yaz")
	port := fs.Int("port", 0, "yerel port (0 = rastgele)")
	replayDir := fs.String("replay", "", "canlı izleme yerine bu kayıt klasörünü oynat")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	ctx, stop := ctxSignal()
	defer stop()

	opt := viewer.Options{FPS: *fps, Quality: *quality, Record: *record, RecordDir: *recDir}
	if *replayDir != "" {
		info, err := viewer.ReplayInfo(*replayDir)
		if err != nil {
			return err
		}
		fmt.Println("Kayıt oynatılıyor:", info)
		opt.ReplayDir, opt.Name = *replayDir, filepath.Base(*replayDir)
		if *record {
			return errors.New("--replay ile --record birlikte kullanılamaz")
		}
	} else {
		c, name, err := open(*srv)
		if err != nil {
			return err
		}
		defer c.Close()
		opt.Client, opt.Name = c, name
		// fail early with a clear message when the agent cannot be reached at all
		pc, cancel := context.WithTimeout(ctx, 15*1e9)
		_, perr := c.Ping(pc)
		cancel()
		if perr != nil && !client.IsCode(perr, "paused") {
			fmt.Fprintf(os.Stderr, "uyarı: %s şu an yanıt vermiyor (%v); pencere bağlanmayı denemeye devam edecek.\n", name, perr)
		}
	}

	v, err := viewer.New(opt)
	if err != nil {
		return err
	}
	ln, err := v.Listen(*port)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var done <-chan struct{}
	if *noOpen {
		fmt.Println("Adres (yalnızca bu PC'de, bu çalışma boyunca geçerli):")
		fmt.Println("  " + v.URL())
	} else {
		d, err := viewer.OpenWindow(runCtx, v.URL(), filepath.Join(client.ClientHome(), "viewer-profile"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "pencere açılamadı:", err)
			fmt.Println("Adresi elle açın:", v.URL())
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
	if err := v.Run(runCtx, ln); err != nil {
		return err
	}
	return nil
}
