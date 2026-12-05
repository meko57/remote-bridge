package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/session"
	"vdsbridge/internal/agent/winsvc"
	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/winx"
)

const (
	firewallRule = "VdsBridge Agent"
	serviceTitle = "VdsBridge Agent"
	serviceDesc  = "Claude ve diğer ajanların bu sunucuyu uçtan uca şifreli (mTLS 1.3) kontrol etmesini sağlar."
)

func requireAdmin() error {
	if !winsvc.IsAdmin() {
		return errors.New("yönetici yetkisi gerekli: PowerShell'i 'Yönetici olarak çalıştır' ile açıp komutu tekrarlayın")
	}
	return nil
}

func portOf(listen string) int {
	if _, p, err := net.SplitHostPort(listen); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			return n
		}
	}
	return proto.DefaultPort
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func cmdInstall(args []string) error {
	fs, home := newFS("install")
	listen := fs.String("listen", "", "dinleme adresi (varsayılan 0.0.0.0:47443)")
	publicHost := fs.String("public-host", "", "VDS'in dışarıdan görünen IP'si veya alan adı (eşleştirme dizesine yazılır)")
	dir := fs.String("dir", filepath.Join(envOr("ProgramFiles", `C:\Program Files`), "VdsBridge"), "program klasörü")
	allow := fs.String("allow-ip", "", "yalnızca bu IP/CIDR'lerden bağlantı kabul et (virgülle)")
	noFW := fs.Bool("no-firewall", false, "güvenlik duvarı kuralı ekleme")
	noStart := fs.Bool("no-start", false, "kurduktan sonra başlatma")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := requireAdmin(); err != nil {
		return err
	}
	src, err := os.Executable()
	if err != nil {
		return err
	}
	dst := filepath.Join(*dir, "vdsagent.exe")

	fmt.Println("1/6 Program dosyası")
	if info, _ := winsvc.Query(proto.ServiceName); info.Installed && info.Running {
		fmt.Println("    çalışan servis güncelleme için durduruluyor...")
		if err := winsvc.Stop(proto.ServiceName); err != nil {
			return err
		}
	}
	if err := winx.CopyExe(src, dst); err != nil {
		return fmt.Errorf("program kopyalanamadı: %w", err)
	}
	fmt.Println("    ", dst)

	fmt.Println("2/6 Durum klasörü ve izinler")
	if err := os.MkdirAll(*home, 0o700); err != nil {
		return err
	}
	if err := winsvc.SecureDir(*home); err != nil {
		fmt.Println("    UYARI:", err)
	}
	fmt.Println("    ", *home, "(yalnızca SYSTEM ve Yöneticiler)")

	fmt.Println("3/6 Yapılandırma ve sertifikalar")
	cfg, err := agent.LoadConfig(agent.ConfigPath(*home))
	if err != nil {
		return err
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	if *publicHost != "" {
		cfg.PublicHost = *publicHost
	}
	if *allow != "" {
		cfg.AllowedIPs = splitList(*allow)
	}
	if err := agent.SaveConfig(agent.ConfigPath(*home), cfg); err != nil {
		return err
	}
	if _, _, created, err := agent.EnsurePKI(*home, cfg); err != nil {
		return err
	} else if created {
		fmt.Println("     yeni özel CA ve sunucu sertifikası üretildi")
	} else {
		fmt.Println("     mevcut CA kullanılıyor")
	}

	fmt.Println("4/6 Windows servisi")
	updated, err := winsvc.Install(proto.ServiceName, dst, []string{"service", "--home", *home}, serviceTitle, serviceDesc)
	if err != nil {
		return err
	}
	if updated {
		fmt.Println("     mevcut servis güncellendi")
	} else {
		fmt.Printf("     %q servisi oluşturuldu (otomatik başlar, hata olursa yeniden başlar)\n", proto.ServiceName)
	}

	fmt.Println("5/6 Güvenlik duvarı")
	if *noFW {
		fmt.Println("     atlandı (--no-firewall)")
	} else if err := winsvc.AllowFirewall(firewallRule, dst, portOf(cfg.Listen), cfg.AllowedIPs); err != nil {
		fmt.Println("     UYARI:", err)
	} else {
		fmt.Printf("     TCP %d gelen bağlantı kuralı eklendi\n", portOf(cfg.Listen))
	}

	fmt.Println("6/6 Başlatma")
	if *noStart {
		fmt.Println("     atlandı (--no-start); 'vdsagent start' ile başlatın")
	} else {
		if err := winsvc.Start(proto.ServiceName); err != nil {
			return err
		}
		fmt.Println("     servis çalışıyor")
		waitHelper(*home, 20*time.Second)
	}

	fmt.Println()
	return printPairing(*home, 0, nil, 0, true)
}

// waitHelper reports whether the session helper came up (best effort, informational).
func waitHelper(home string, wait time.Duration) {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if s, err := session.ReadSnapshot(agent.StatusPath(home)); err == nil && time.Since(parseTime(s.Updated)) < time.Minute {
			if s.Helper.Ready {
				fmt.Printf("     masaüstü yardımcısı hazır (oturum %d, %s, yükseltilmiş=%v)\n", s.Helper.Session, s.Helper.User, s.Helper.Elevated)
				return
			}
			if s.Error != "" && len(s.Sessions) > 0 && time.Since(deadline.Add(-wait)) > 6*time.Second {
				fmt.Println("     masaüstü yardımcısı henüz yok:", s.Error)
				return
			}
		}
		time.Sleep(700 * time.Millisecond)
	}
	fmt.Println("     masaüstü yardımcısı henüz hazır değil (oturum açılınca otomatik başlar); ayrıntı: vdsagent doctor")
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func cmdUninstall(args []string) error {
	fs, home := newFS("uninstall")
	purge := fs.Bool("purge", false, "durum klasörünü de sil (CA, yetkili istemciler, günlükler)")
	yes := fs.Bool("yes", false, "--purge için onay")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := requireAdmin(); err != nil {
		return err
	}
	if *purge && !*yes {
		return errors.New("--purge CA'yı ve tüm istemci kayıtlarını geri alınamaz biçimde siler; onaylamak için --yes ekleyin")
	}
	if err := winsvc.Remove(proto.ServiceName); err != nil {
		return err
	}
	fmt.Println("servis kaldırıldı")
	_ = winsvc.RemoveFirewall(firewallRule)
	fmt.Println("güvenlik duvarı kuralı kaldırıldı")
	if *purge {
		if err := os.RemoveAll(*home); err != nil {
			return fmt.Errorf("%s silinemedi: %w", *home, err)
		}
		fmt.Println("durum klasörü silindi:", *home)
	} else {
		fmt.Println("durum klasörü korundu (CA ve istemci kayıtları):", *home, "; tamamen silmek için --purge --yes")
	}
	fmt.Println("program dosyası bırakıldı (çalışan bu program kendini silemez): klasörü elle silebilirsiniz")
	return nil
}

func cmdControl(cmd string, args []string) error {
	fs, _ := newFS(cmd)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := requireAdmin(); err != nil {
		return err
	}
	switch cmd {
	case "start":
		if err := winsvc.Start(proto.ServiceName); err != nil {
			return err
		}
		fmt.Println("servis çalışıyor")
	case "stop":
		if err := winsvc.Stop(proto.ServiceName); err != nil {
			return err
		}
		fmt.Println("servis durdu")
	case "restart":
		if err := winsvc.Stop(proto.ServiceName); err != nil {
			return err
		}
		if err := winsvc.Start(proto.ServiceName); err != nil {
			return err
		}
		fmt.Println("servis yeniden başlatıldı")
	}
	return nil
}

func cmdStatus(args []string) error {
	fs, home := newFS("status")
	if err := fs.Parse(args); err != nil {
		return err
	}
	info, err := winsvc.Query(proto.ServiceName)
	if err != nil {
		return err
	}
	switch {
	case !info.Installed:
		fmt.Println("servis:        kurulu değil (vdsagent install)")
	default:
		fmt.Println("servis:       ", info.State)
	}
	cfg, cerr := agent.LoadConfig(agent.ConfigPath(*home))
	if cerr == nil {
		open := "kapalı"
		if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(portOf(cfg.Listen))), 2*time.Second); err == nil {
			c.Close()
			open = "açık"
		}
		fmt.Printf("dinleme:       %s (yerel bağlantı testi: %s)\n", cfg.Listen, open)
	}
	if reg, err := pki.OpenRegistry(agent.RegistryPath(*home)); err == nil {
		fmt.Println("yetkili istemci:", len(reg.List()))
	}
	if s, err := session.ReadSnapshot(agent.StatusPath(*home)); err == nil {
		h := s.Helper
		if h.Ready {
			fmt.Printf("yardımcı:      hazır (oturum %d, %s, yükseltilmiş=%v, pid %d)\n", h.Session, h.User, h.Elevated, h.PID)
		} else {
			fmt.Printf("yardımcı:      yok: %s\n", s.Error)
		}
		for _, e := range s.Sessions {
			if e.User != "" {
				fmt.Printf("oturum %-3d     %-13s %s (%s)\n", e.ID, e.State, e.User, e.Station)
			}
		}
	} else if info.Running {
		fmt.Println("yardımcı:      durum dosyası okunamadı (yönetici olarak çalıştırın):", err)
	}
	fmt.Println("sürüm:        ", proto.Version)
	return nil
}

func cmdHarden(args []string) error {
	fs, home := newFS("harden")
	allow := fs.String("allow-ip", "", "yalnızca bu IP/CIDR'lerden bağlantı kabul et (virgülle)")
	anyIP := fs.Bool("any", false, "IP kısıtını kaldır")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := requireAdmin(); err != nil {
		return err
	}
	cfg, err := agent.LoadConfig(agent.ConfigPath(*home))
	if err != nil {
		return err
	}
	switch {
	case *anyIP:
		cfg.AllowedIPs = nil
	case *allow != "":
		cfg.AllowedIPs = splitList(*allow)
	}
	if err := agent.SaveConfig(agent.ConfigPath(*home), cfg); err != nil {
		return err
	}
	if err := winsvc.SecureDir(*home); err != nil {
		fmt.Println("UYARI:", err)
	} else {
		fmt.Println("durum klasörü izinleri: yalnızca SYSTEM ve Yöneticiler")
	}
	exe := filepath.Join(envOr("ProgramFiles", `C:\Program Files`), "VdsBridge", "vdsagent.exe")
	if err := winsvc.AllowFirewall(firewallRule, exe, portOf(cfg.Listen), cfg.AllowedIPs); err != nil {
		fmt.Println("UYARI:", err)
	} else if len(cfg.AllowedIPs) > 0 {
		fmt.Println("güvenlik duvarı ve ajan yalnızca şu adresleri kabul ediyor:", strings.Join(cfg.AllowedIPs, ", "))
	} else {
		fmt.Println("IP kısıtı yok: mTLS dışında erişim engeli yok. Sabit IP'niz varsa --allow-ip önerilir.")
	}
	fmt.Printf("özellikler: exec=%v files=%v desktop=%v clipboard=%v (değiştirmek için: vdsagent config set features.exec false)\n",
		cfg.Features.Exec, cfg.Features.Files, cfg.Features.Desktop, cfg.Features.Clipboard)
	return nil
}
