package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
)

func cmdPair(args []string) error {
	fs, _ := newFS("pair")
	name := fs.String("name", "", "bu VDS için ad (varsayılan: VDS'in kendi adı)")
	rdp := fs.String("rdp-host", "", "Uzak Masaüstü adresi (varsayılan: ajan adresi)")
	def := fs.Bool("default", false, "varsayılan VDS yap")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("kullanım: vdsctl pair <vdsb1....>")
	}
	ctx, stop := ctxSignal()
	defer stop()
	p, err := client.Pair(ctx, store(), strings.TrimSpace(pos[0]), *name, *rdp, *def)
	if err != nil {
		return err
	}
	fmt.Printf("Eşleşildi: %s (%s, port %d)\n", p.Name, strings.Join(p.Hosts, ", "), p.Port)
	fmt.Printf("CA parmak izi: %s\n", p.CAFP)
	fmt.Println("Özel anahtar bu PC'de DPAPI ile korunur ve hiçbir yere gönderilmez.")
	fmt.Println("Sonraki adım: \"VdsBridge Canlı İzleyici\" uygulamasını açın (vdsctl view), sonra  vdsctl status  ve  vdsctl mcp-config claude-code")
	return nil
}

func cmdList(args []string) error {
	profiles, def, err := store().List()
	if err != nil {
		return err
	}
	if len(profiles) == 0 {
		fmt.Println("eşleşmiş VDS yok (vdsctl pair <dize>)")
		return nil
	}
	for _, p := range profiles {
		mark := " "
		if p.Name == def || len(profiles) == 1 {
			mark = "*"
		}
		fmt.Printf("%s %-16s %s:%d  eşleşme %s  CA %s\n", mark, p.Name, strings.Join(p.Hosts, ","), p.Port, p.AddedAt, p.CAFP)
	}
	return nil
}

func cmdDefault(args []string) error {
	if len(args) != 1 {
		return errors.New("kullanım: vdsctl default <ad>")
	}
	if err := store().SetDefault(args[0]); err != nil {
		return err
	}
	fmt.Println("varsayılan:", args[0])
	return nil
}

func cmdRemove(args []string) error {
	if len(args) != 1 {
		return errors.New("kullanım: vdsctl remove <ad>")
	}
	if err := store().Remove(args[0]); err != nil {
		return err
	}
	fmt.Printf("%s bu PC'den silindi. VDS'te erişimi de kaldırmak için: vdsagent clients, vdsagent revoke <ad>\n", args[0])
	return nil
}

func cmdPing(args []string) error {
	fs, srv := newFS("ping")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	c, name, err := open(*srv)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := ctxSignal()
	defer stop()
	for i := 0; i < 3; i++ {
		t0 := time.Now()
		r, err := c.Ping(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		fmt.Printf("%s: ajan %s, istemci %q, %d ms\n", name, r.Version, r.Client, time.Since(t0).Milliseconds())
	}
	return nil
}

func cmdStatus(args []string) error {
	fs, srv := newFS("status")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	c, name, err := open(*srv)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := ctxSignal()
	defer stop()
	info, err := c.Info(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	fmt.Printf("%s: %s, %s %s, ajan %s\n", name, info.Hostname, info.OS, info.Build, info.Agent)
	fmt.Printf("Açık kalma süresi %s, RAM boş %s / %s, %d CPU\n", (time.Duration(info.UptimeSec) * time.Second).String(), human(int64(info.MemFree)), human(int64(info.MemTotal)), info.CPUs)
	for _, d := range info.Disks {
		fmt.Printf("Disk %s: %s boş / %s\n", d.Drive, human(int64(d.Free)), human(int64(d.Total)))
	}
	f := info.Features
	fmt.Printf("Özellikler: exec=%v dosya=%v masaüstü=%v pano=%v\n", f.Exec, f.Files, f.Desktop, f.Clipboard)
	if info.Control.Paused {
		fmt.Printf("DURDURULDU: Claude'un işlemleri reddediliyor (%s %s). Açmak için 'vdsctl view' penceresindeki Devam et düğmesi veya VDS'te 'vdsagent resume'.\n", info.Control.By, info.Control.Reason)
	}
	h := info.Session.Helper
	if h.Ready {
		fmt.Printf("Masaüstü: hazır (oturum %d, %s, yükseltilmiş=%v)\n", h.Session, h.User, h.Elevated)
	} else {
		fmt.Printf("Masaüstü: HAZIR DEĞİL (%s) -> vdsctl wake\n", h.Detail)
	}
	for _, s := range info.Session.Sessions {
		if s.User != "" {
			fmt.Printf("  oturum %d: %s, %s (%s)\n", s.ID, s.User, s.State, s.Station)
		}
	}
	return nil
}

func cmdWake(args []string) error {
	fs, srv := newFS("wake")
	noRDP := fs.Bool("no-rdp", false, "yalnızca var olan oturumu konsola bağla, RDP ile oturum açma")
	wait := fs.Duration("wait", 2*time.Minute, "RDP oturum açma için en çok bekleme")
	save := fs.Bool("save-credentials", false, "RDP kimlik bilgisini Windows'a kaydet (parolayı Windows sorar)")
	user := fs.String("user", "", "--save-credentials ile kullanıcı adı (DOMAIN\\kullanıcı veya VDS\\kullanıcı)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	c, name, err := open(*srv)
	if err != nil {
		return err
	}
	defer c.Close()
	if *save {
		if *user == "" {
			return errors.New("--save-credentials için --user gerekir")
		}
		host := c.P.RDPHost
		if host == "" {
			host = c.Host()
		}
		fmt.Printf("Windows, TERMSRV/%s için %s kullanıcısının parolasını soracak; parola bu programa uğramaz.\n", host, *user)
		return client.SaveCredentials(host, *user)
	}
	ctx, stop := ctxSignal()
	defer stop()
	res, err := c.Wake(ctx, client.WakeOptions{NoRDP: *noRDP, Wait: *wait, Log: func(m string) { fmt.Println(" -", m) }})
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if !res.Ready {
		return errors.New("masaüstü hazırlanamadı; kilit ekranı veya UAC olabilir: makinede elle açın")
	}
	fmt.Printf("Masaüstü hazır: oturum %d, %s\n", res.Status.Helper.Session, res.Status.Helper.User)
	return nil
}

func cmdExec(args []string) error {
	fs, srv := newFS("exec")
	shell := fs.String("shell", "powershell", "powershell | pwsh | cmd")
	cwd := fs.String("cwd", "", "çalışma klasörü (VDS'te)")
	timeout := fs.Int("timeout", 120, "saniye")
	system := fs.Bool("system", false, "SYSTEM olarak çalıştır")
	bg := fs.Bool("bg", false, "arka plan işi olarak başlat")
	// the command is everything after the flags: stop at the first non-flag argument
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("kullanım: vdsctl exec [seçenekler] <komut...>")
	}
	c, name, err := open(*srv)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := ctxSignal()
	defer stop()
	req := proto.ExecRequest{Command: strings.Join(fs.Args(), " "), Shell: *shell, Cwd: *cwd, TimeoutSec: *timeout, Background: *bg}
	if *system {
		req.RunAs = "system"
	}
	r, err := c.Exec(ctx, req)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if r.JobID != "" {
		fmt.Printf("arka plan işi: %s\n", r.JobID)
		return nil
	}
	fmt.Fprint(os.Stdout, r.Stdout)
	fmt.Fprint(os.Stderr, r.Stderr)
	if r.TimedOut {
		fmt.Fprintln(os.Stderr, "zaman aşımı: komut sonlandırıldı")
		return exitError(124)
	}
	if r.Truncated {
		fmt.Fprintln(os.Stderr, "(çıktı kesildi)")
	}
	if r.ExitCode != 0 {
		return exitError(r.ExitCode)
	}
	return nil
}

func cmdLs(args []string) error {
	fs, srv := newFS("ls")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	path := ""
	if len(pos) > 0 {
		path = strings.Join(pos, " ")
	}
	c, name, err := open(*srv)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := ctxSignal()
	defer stop()
	fl, err := c.FsList(ctx, path)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	fmt.Printf("%s (%d öğe)\n", fl.Path, len(fl.Entries))
	for _, e := range fl.Entries {
		size := ""
		if e.Type == "file" {
			size = human(e.Size)
		}
		fmt.Printf("%-5s %10s  %-16s %s\n", e.Type, size, e.ModTime, e.Name)
	}
	if fl.Truncated {
		fmt.Println("(liste kesildi)")
	}
	return nil
}

func transfer(args []string, upload bool) error {
	fs, srv := newFS("transfer")
	over := fs.Bool("overwrite", false, "var olan dosyaların üzerine yaz")
	noVerify := fs.Bool("no-verify", false, "indirmede SHA-256 karşılaştırmasını atla")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		if upload {
			return errors.New("kullanım: vdsctl put <yerel> <uzak> [--overwrite]")
		}
		return errors.New("kullanım: vdsctl get <uzak> <yerel> [--overwrite]")
	}
	c, name, err := open(*srv)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := ctxSignal()
	defer stop()
	o := client.TransferOpts{Overwrite: *over, NoVerify: *noVerify, Progress: progressPrinter()}
	var r client.TransferResult
	if upload {
		r, err = c.Upload(ctx, pos[0], pos[1], o)
	} else {
		r, err = c.Download(ctx, pos[0], pos[1], o)
	}
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	extra := ""
	if r.Files > 0 {
		extra = fmt.Sprintf(", %d dosya", r.Files)
	}
	if r.Resumed > 0 {
		extra += fmt.Sprintf(", %s'dan devam edildi", human(r.Resumed))
	}
	fmt.Printf("%s (%s%s) sha256 %s\n", r.Path, human(r.Size), extra, r.SHA256)
	return nil
}

func cmdPut(args []string) error { return transfer(args, true) }
func cmdGet(args []string) error { return transfer(args, false) }

func cmdShot(args []string) error {
	fs, srv := newFS("shot")
	out := fs.String("o", "vds-shot.png", "çıktı dosyası")
	edge := fs.Int("max-edge", 1568, "en uzun kenar (piksel)")
	mon := fs.Int("monitor", 0, "monitör (0 = tümü)")
	format := fs.String("format", "", "png | jpeg (varsayılan: dosya uzantısından)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	f := *format
	if f == "" {
		f = "png"
		if l := strings.ToLower(*out); strings.HasSuffix(l, ".jpg") || strings.HasSuffix(l, ".jpeg") {
			f = "jpeg"
		}
	}
	c, name, err := open(*srv)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := ctxSignal()
	defer stop()
	img, meta, err := c.Screenshot(ctx, proto.ScreenshotArgs{Monitor: *mon, MaxEdge: *edge, Format: f, Quality: 85, Cursor: true})
	if err != nil {
		if client.IsCode(err, "no_session") {
			return fmt.Errorf("%s: masaüstü oturumu yok -> vdsctl wake: %w", name, err)
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := os.WriteFile(*out, img, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %dx%d (gerçek %dx%d, ölçek %.3f)\n", *out, meta.Width, meta.Height, meta.OrigWidth, meta.OrigHeight, meta.Scale)
	if meta.Warning != "" {
		fmt.Println("UYARI:", meta.Warning)
	}
	return nil
}

var _ = context.Background
