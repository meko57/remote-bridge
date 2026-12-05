package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/session"
	"vdsbridge/internal/agent/winsvc"
	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
)

type report struct {
	errs, warns int
}

func (r *report) add(level, name, detail, fix string) {
	tag := map[string]string{"OK": "[ OK  ]", "UYARI": "[UYARI]", "HATA": "[HATA ]", "BİLGİ": "[BİLGİ]"}[level]
	switch level {
	case "HATA":
		r.errs++
	case "UYARI":
		r.warns++
	}
	fmt.Printf("%s %s", tag, name)
	if detail != "" {
		fmt.Printf(": %s", detail)
	}
	fmt.Println()
	if fix != "" {
		fmt.Printf("         -> %s\n", fix)
	}
}

func regInt(root registry.Key, path, name string) (uint64, bool) {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return 0, false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(name)
	return v, err == nil
}

func cmdDoctor(args []string) error {
	fs, home := newFS("doctor")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var r report
	info := agent.CollectInfo()
	r.add("BİLGİ", "Sistem", fmt.Sprintf("%s %s, ajan %s", info.OS, info.Build, proto.Version), "")
	if winsvc.IsAdmin() {
		r.add("OK", "Yönetici yetkisi", "var", "")
	} else {
		r.add("BİLGİ", "Yönetici yetkisi", "yok: bazı denetimler (durum klasörü, güvenlik duvarı) okunamayabilir", "tam denetim için PowerShell'i yönetici olarak açın")
	}

	// state directory + config
	cfg, cerr := agent.LoadConfig(agent.ConfigPath(*home))
	if _, err := os.Stat(*home); err != nil {
		r.add("HATA", "Durum klasörü", *home+" yok", "vdsagent install")
	} else if cerr != nil {
		r.add("HATA", "Yapılandırma", cerr.Error(), "config.json'u düzeltin veya silin (varsayılanlar kullanılır)")
	} else {
		r.add("OK", "Yapılandırma", fmt.Sprintf("%s, dinleme %s", agent.ConfigPath(*home), cfg.Listen), "")
	}

	// certificates
	for _, f := range []string{"ca.crt", "ca.key", "server.crt", "server.key"} {
		if _, err := os.Stat(filepath.Join(*home, f)); err != nil {
			if os.IsNotExist(err) {
				r.add("UYARI", "Sertifika dosyası", f+" yok", "vdsagent install veya vdsagent pair ilk çalıştırmada üretir")
			} else {
				r.add("BİLGİ", "Sertifika dosyası", f+" okunamadı (yönetici gerekir)", "")
			}
		}
	}

	// service
	svcInfo, serr := winsvc.Query(proto.ServiceName)
	switch {
	case serr != nil:
		r.add("UYARI", "Servis", serr.Error(), "")
	case !svcInfo.Installed:
		r.add("UYARI", "Servis", "kurulu değil", "vdsagent install (yönetici)")
	case svcInfo.Running:
		r.add("OK", "Servis", "çalışıyor", "")
	default:
		r.add("HATA", "Servis", "kurulu ama "+svcInfo.State, "vdsagent start; sorun sürerse: vdsagent logs")
	}

	// port
	port := portOf(cfg.Listen)
	if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 2*time.Second); err == nil {
		c.Close()
		r.add("OK", "Port", fmt.Sprintf("TCP %d yerel olarak yanıt veriyor", port), "")
	} else if svcInfo.Running {
		r.add("HATA", "Port", fmt.Sprintf("servis çalışıyor ama TCP %d yanıt vermiyor: %v", port, err), "port başka bir programda olabilir: vdsagent config set listen 0.0.0.0:<başka-port>, sonra vdsagent restart")
	} else {
		r.add("BİLGİ", "Port", fmt.Sprintf("TCP %d dinlenmiyor (servis çalışmıyor)", port), "")
	}

	// firewall
	if winsvc.FirewallRuleExists(firewallRule) {
		r.add("OK", "Windows güvenlik duvarı", fmt.Sprintf("%q kuralı var", firewallRule), "")
	} else if winsvc.IsAdmin() {
		r.add("UYARI", "Windows güvenlik duvarı", "gelen bağlantı kuralı yok", "vdsagent harden (kuralı yeniden oluşturur)")
	} else {
		r.add("BİLGİ", "Windows güvenlik duvarı", "kural okunamadı (yönetici gerekir)", "")
	}
	r.add("BİLGİ", "Sağlayıcı güvenlik duvarı", fmt.Sprintf("VDS sağlayıcınızın panelinde TCP %d girişi ayrıca açık olmalı (buradan denetlenemez)", port), "")

	// exposure
	if len(cfg.AllowedIPs) == 0 {
		r.add("BİLGİ", "IP kısıtı", "yok: kimlik doğrulama yalnızca mTLS ile", "sabit IP'niz varsa: vdsagent harden --allow-ip <IP>")
	} else {
		r.add("OK", "IP kısıtı", strings.Join(cfg.AllowedIPs, ", "), "")
	}
	if cfg.PublicHost == "" {
		r.add("UYARI", "Genel adres", "public_host ayarlı değil; eşleştirme dizesine yalnızca yerel IP'ler girer", "vdsagent config set public_host <genel-IP>")
	} else {
		r.add("OK", "Genel adres", cfg.PublicHost, "")
	}
	if reg, err := pki.OpenRegistry(agent.RegistryPath(*home)); err == nil {
		if n := len(reg.List()); n == 0 {
			r.add("UYARI", "Yetkili istemci", "yok", "vdsagent pair")
		} else {
			r.add("OK", "Yetkili istemci", fmt.Sprintf("%d", n), "")
		}
	}

	// sessions (live)
	list, lerr := session.ListSessions()
	userSessions, disconnected := 0, 0
	if lerr != nil {
		r.add("HATA", "Oturumlar", lerr.Error(), "")
	} else {
		for _, s := range list {
			if s.User == "" || s.ID == 0 {
				continue
			}
			userSessions++
			if s.State == "disconnected" {
				disconnected++
			}
			r.add("BİLGİ", fmt.Sprintf("Oturum %d", s.ID), fmt.Sprintf("%s, %s (%s)", s.User, s.State, s.Station), "")
		}
		if userSessions == 0 {
			r.add("UYARI", "Masaüstü oturumu", "açık kullanıcı oturumu yok: ekran/fare/klavye çalışmaz", "Uzak Masaüstü ile bir kez oturum açın; sonra vdsctl wake (veya vds_wake) kopuk oturumu konsola bağlar")
		}
	}
	if root := os.Getenv("SystemRoot"); root != "" {
		if _, err := os.Stat(filepath.Join(root, "System32", "tscon.exe")); err != nil {
			r.add("UYARI", "tscon.exe", "bulunamadı: kopuk oturum konsola bağlanamaz", "Windows Server'da bulunması gerekir; bu bir İş İstasyonu sürümü olabilir")
		}
	}
	if disconnected > 0 && !cfg.AutoAttachConsole {
		r.add("UYARI", "Kopuk oturum", "var ama auto_attach_console kapalı: ekran görüntüsü siyah olur", "vdsagent config set auto_attach_console true")
	}
	if cfg.AgentUser == "" {
		r.add("BİLGİ", "Claude'un oturumu", "ortak: siz bağlıyken fare/klavye ortaktır", "bağımsız imleç için: vdsagent agentuser create")
	} else {
		bare := cfg.AgentUser
		if i := strings.LastIndexByte(bare, '\\'); i >= 0 {
			bare = bare[i+1:]
		}
		switch mine := session.FilterUser(list, cfg.AgentUser); {
		case !winsvc.UserExists(bare):
			r.add("HATA", "Claude'un hesabı", fmt.Sprintf("%q adlı yerel hesap yok: Claude'un oturumu açılamaz", cfg.AgentUser), "vdsagent agentuser create")
		case len(mine) == 0:
			r.add("UYARI", "Claude'un oturumu", fmt.Sprintf("%q hesabının oturumu yok", cfg.AgentUser), "Uzak Masaüstü ile bu hesapla bir kez girip pencereyi kapatın (X)")
		default:
			r.add("OK", "Claude'un oturumu", fmt.Sprintf("ayrı hesap %q, oturum %d (%s): imleciniz bağımsız", cfg.AgentUser, mine[0].ID, mine[0].State), "")
		}
	}

	// helper
	if snap, err := session.ReadSnapshot(agent.StatusPath(*home)); err == nil && svcInfo.Running {
		h := snap.Helper
		switch {
		case h.Ready:
			r.add("OK", "Masaüstü yardımcısı", fmt.Sprintf("hazır: oturum %d, %s, pid %d", h.Session, h.User, h.PID), "")
			if cfg.HelperElevated && !h.Elevated {
				r.add("UYARI", "Yükseltilmiş yetki", "yardımcı yönetici belirteciyle çalışmıyor (hesap Yöneticiler grubunda değil olabilir)", "oturumdaki kullanıcıyı Administrators grubuna ekleyin")
			}
		case snap.Error != "":
			r.add("UYARI", "Masaüstü yardımcısı", snap.Error, "ayrıntı için: vdsagent logs")
		default:
			r.add("UYARI", "Masaüstü yardımcısı", "henüz hazır değil", "")
		}
	} else if svcInfo.Running {
		r.add("BİLGİ", "Masaüstü yardımcısı", "durum dosyası okunamadı (yönetici gerekir)", "")
	}

	// RDP / session policy
	if v, ok := regInt(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Terminal Server`, "fDenyTSConnections"); ok {
		if v == 0 {
			r.add("OK", "Uzak Masaüstü", "açık", "")
		} else {
			r.add("BİLGİ", "Uzak Masaüstü", "kapalı (RDP ile giriş yapamazsınız)", "")
		}
	}
	for _, k := range []string{`SOFTWARE\Policies\Microsoft\Windows NT\Terminal Services`, `SYSTEM\CurrentControlSet\Control\Terminal Server\WinStations\RDP-Tcp`} {
		if v, ok := regInt(registry.LOCAL_MACHINE, k, "MaxDisconnectionTime"); ok && v > 0 {
			r.add("UYARI", "Kopuk oturum süresi", fmt.Sprintf("kopuk oturumlar %d dakika sonra kapatılıyor (%s)", v/60000, k), "kapanırsa oturumdaki programlar da gider; grup ilkesinde 'Kopuk oturumlar için zaman sınırı'nı Hiçbir zaman yapın")
		}
	}

	// audit
	if st, err := os.Stat(filepath.Join(agent.LogDir(*home), "audit.log")); err == nil {
		r.add("BİLGİ", "Denetim günlüğü", fmt.Sprintf("son kayıt %s (vdsagent logs --audit)", st.ModTime().Local().Format("02.01.2006 15:04")), "")
	}

	fmt.Println()
	switch {
	case r.errs > 0:
		return fmt.Errorf("%d hata, %d uyarı", r.errs, r.warns)
	case r.warns > 0:
		fmt.Printf("%d uyarı var; ajan çalışabilir.\n", r.warns)
	default:
		fmt.Println("Her şey yolunda görünüyor.")
	}
	return nil
}
