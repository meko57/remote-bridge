package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/winsvc"
	"vdsbridge/internal/consolex"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/winx"
)

// cmdWizard is what happens when vdsagent.exe is started without arguments (double-click) or
// as "vdsagent setup": a guided installer / manager. Every step it takes is also available as a
// plain command (install, pair, agentuser, ...), so nothing here is a hidden path.
func cmdWizard(args []string) error {
	fs, home := newFS("setup")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	p := consolex.NewPrompter()
	if !winsvc.IsAdmin() {
		fmt.Println("VdsBridge kurulumu yönetici yetkisi ister; Windows onay penceresi (UAC) açılıyor...")
		if err := winx.Elevate(exe, append([]string{"setup"}, args...)); err != nil {
			if errors.Is(err, winx.ErrDeclined) {
				fmt.Println("Onay verilmedi, kurulum yapılmadı.")
			} else {
				fmt.Println("Yönetici olarak yeniden başlatılamadı:", err)
			}
			if consolex.OwnConsole() {
				p.Pause("")
			}
			return nil
		}
		fmt.Println("Yönetici penceresi açıldı; kurulum orada sürüyor, bu pencereyi kapatabilirsiniz.")
		return nil
	}
	if consolex.OwnConsole() {
		defer p.Pause("")
	}
	return wizardMain(p, *home, exe)
}

func wizardMain(p *consolex.Prompter, home, exe string) error {
	fmt.Printf("\nVdsBridge ajanı %s: kurulum ve yönetim sihirbazı\n", proto.Version)
	fmt.Println(strings.Repeat("=", 56))
	for {
		info, _ := winsvc.Query(proto.ServiceName)
		if !info.Installed {
			if err := wizardInstall(p, home, exe); err != nil {
				fmt.Println("\nHATA:", err)
				return nil
			}
			if !p.Confirm("\nBaşka bir işlem yapmak ister misiniz (menü)?", false) {
				return nil
			}
			continue
		}
		fmt.Printf("\nKurulu servis: %s   (bu exe: %s", info.State, proto.Version)
		if v := installedVersion(); v != "" {
			fmt.Printf("; kurulu: %s", v)
		}
		fmt.Println(")")
		if cfg, err := agent.LoadConfig(agent.ConfigPath(home)); err == nil {
			if cfg.AgentUser != "" {
				fmt.Printf("Claude'un oturumu: ayrı hesap %q (imleciniz bağımsız)\n", cfg.AgentUser)
			} else {
				fmt.Println("Claude'un oturumu: ortak (siz bağlıyken fare/klavye ortaktır)")
			}
		}
		fmt.Println()
		fmt.Println("  1) Yeni bilgisayar eşleştir (eşleştirme dizesi üret)")
		fmt.Println("  2) Durum ve sağlık denetimi")
		fmt.Println("  3) Claude'u durdur / yeniden aç")
		fmt.Println("  4) Bağımsız Claude oturumu (ayrı hesap): kur / kapat")
		fmt.Println("  5) Bu exe ile güncelle")
		fmt.Println("  6) Kaldır")
		fmt.Println("  0) Çık")
		choice := p.Choose("\nSeçiminiz")
		fmt.Println()
		var err error
		switch choice {
		case "1":
			err = printPairing(home, 0, nil, 0, false)
		case "2":
			err = cmdDoctor([]string{"--home", home})
		case "3":
			err = wizardPause(p, home)
		case "4":
			err = wizardAgentUser(p, home)
		case "5":
			err = cmdInstall([]string{"--home", home})
		case "6":
			err = wizardUninstall(p, home)
		case "0", "":
			return nil
		default:
			fmt.Println("Geçersiz seçim.")
		}
		if err != nil {
			fmt.Println("HATA:", err)
		}
	}
}

func wizardInstall(p *consolex.Prompter, home, exe string) error {
	fmt.Println()
	fmt.Println("Bu bilgisayarı (VDS), Claude'un uçtan uca şifreli bağlanıp yönetebilmesi için hazırlarım:")
	fmt.Println("  • Windows hizmeti kurar (SYSTEM olarak, açılışta kendiliğinden başlar)")
	fmt.Println("  • Güvenlik duvarında ajanın TCP portunu açar")
	fmt.Println("  • Bağlantıyı yalnızca sizin eşleştirdiğiniz bilgisayarlar kurabilir (karşılıklı TLS 1.3 sertifikası)")
	fmt.Println("  • Hiçbir veri internete gönderilmez; kaldırmak için bu programı yeniden çalıştırın")
	fmt.Println()

	cfg, _ := agent.LoadConfig(agent.ConfigPath(home))
	def := cfg.PublicHost
	if def == "" {
		def = guessPublicHost()
	}
	host := p.Ask("Bu VDS'e dışarıdan hangi IP veya alan adıyla ulaşılıyor", def)
	port := p.Ask("Ajan portu (TCP)", fmt.Sprint(portOf(cfg.Listen)))
	if _, err := net.LookupPort("tcp", port); err != nil {
		return fmt.Errorf("geçersiz port: %q", port)
	}
	fmt.Println("İsterseniz yalnızca kendi IP adresinizden gelen bağlantılara izin verebilirsiniz (daha güvenli).")
	fmt.Println("Evinizin/ofisinizin IP'sini bilmiyorsanız boş bırakın; sertifika yine zorunludur.")
	allow := p.Ask("İzin verilen IP/CIDR listesi (virgülle, boş = herkes)", strings.Join(cfg.AllowedIPs, ","))
	if !p.Confirm("\nKurulsun mu?", true) {
		fmt.Println("Vazgeçildi, hiçbir şey değiştirilmedi.")
		return nil
	}
	fmt.Println()
	args := []string{"--home", home, "--listen", "0.0.0.0:" + port}
	if host != "" {
		args = append(args, "--public-host", host)
	}
	if allow != "" {
		args = append(args, "--allow-ip", allow)
	}
	if err := cmdInstall(args); err != nil {
		return err
	}
	fmt.Println()
	if p.Confirm("Claude'un fare imleci sizin Uzak Masaüstü imlecinizden BAĞIMSIZ olsun mu (ayrı Windows hesabı kurulur)?", true) {
		fmt.Println()
		if err := wizardAgentUser(p, home); err != nil {
			fmt.Println("HATA:", err)
		}
	} else {
		fmt.Println("Tamam: Claude sizin oturumunuzu kullanır. Sonra istenirse: vdsagent agentuser create")
	}
	fmt.Println("\nSıradaki adım: kendi bilgisayarınızda VdsBridge uygulamasını açıp yukarıdaki vdsb1.... dizesini yapıştırın.")
	return nil
}

func wizardAgentUser(p *consolex.Prompter, home string) error {
	cfg, err := agent.LoadConfig(agent.ConfigPath(home))
	if err != nil {
		return err
	}
	if cfg.AgentUser != "" {
		fmt.Printf("Bağımsız oturum şu an AÇIK (hesap %q).\n", cfg.AgentUser)
		if p.Confirm("Kapatılsın mı (Claude yine sizin oturumunuzu kullansın)?", false) {
			return agentUserSet(home, "", "Bağımsız oturum kapatıldı: ajan yine en uygun oturumu kullanır.")
		}
		return nil
	}
	fmt.Println("Her Windows oturumunun tek bir fare imleci ve klavye odağı vardır. Claude sizinle aynı oturumu")
	fmt.Println("kullanırsa imleci ve klavyeyi paylaşırsınız. Çözüm: Claude'a ayrı bir Windows hesabı vermek.")
	fmt.Println("Siz kendi hesabınızla Uzak Masaüstü'nde çalışırsınız; Claude ayrı oturumda (VDS konsolunda) çalışır.")
	fmt.Println("Bedeli: Claude başka bir kullanıcı profilinde çalışır (masaüstü ve belgeleriniz ona ait değil,")
	fmt.Println("ama yönetici olduğu için her yere erişebilir).")
	fmt.Println()
	if !p.Confirm("Claude için yeni bir yerel hesap oluşturulsun mu?", true) {
		return nil
	}
	name := p.Ask("Hesap adı", defaultAgentUser)
	admin := p.Confirm("Yönetici yetkisi verilsin mi (tam yönetim için evet; sınırlamak için hayır)?", true)
	fmt.Println()
	return agentUserCreate(home, name, admin, p)
}

func wizardPause(p *consolex.Prompter, home string) error {
	st := agent.ReadControl(home)
	if st.Paused {
		fmt.Printf("Claude şu an DURDURULMUŞ (%s).\n", st.Reason)
		if p.Confirm("Yeniden açılsın mı?", true) {
			return cmdResume([]string{"--home", home})
		}
		return nil
	}
	if p.Confirm("Claude'un erişimi şimdi durdurulsun mu (çalışan işlemler iptal edilir)?", true) {
		return cmdPause([]string{"--home", home, "--reason", "sihirbazdan durduruldu"})
	}
	return nil
}

func wizardUninstall(p *consolex.Prompter, home string) error {
	if !p.Confirm("VdsBridge servisi ve güvenlik duvarı kuralı kaldırılsın mı?", false) {
		return nil
	}
	args := []string{"--home", home}
	if p.Confirm("Durum klasörü de silinsin mi (CA, eşleşmiş bilgisayarlar, günlükler; geri alınamaz)?", false) {
		args = append(args, "--purge", "--yes")
	}
	if err := cmdUninstall(args); err != nil {
		return err
	}
	if cfg, err := agent.LoadConfig(agent.ConfigPath(home)); err == nil && cfg.AgentUser != "" {
		fmt.Printf("\nNot: %q hesabı silinmedi. Gerekirse:  net user %s /delete\n", cfg.AgentUser, cfg.AgentUser)
	}
	return nil
}

// installedVersion asks the installed copy for its version ("" when there is none).
func installedVersion() string {
	exe := filepath.Join(winx.EnvOr("ProgramFiles", `C:\Program Files`), "VdsBridge", "vdsagent.exe")
	if _, err := os.Stat(exe); err != nil {
		return ""
	}
	cmd := exec.Command(exe, "version")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	f := strings.Fields(string(out)) // "vdsagent 0.4.0 (windows/amd64, go1...)"
	if len(f) >= 2 {
		return f[1]
	}
	return ""
}

// guessPublicHost proposes an address of this machine that is reachable from outside: the
// first public IPv4 that sits directly on a network adapter (typical for a VDS). No lookup
// service is contacted; "" when the machine is behind NAT.
func guessPublicHost() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip := ipn.IP.To4(); ip != nil && isPublicIPv4(ip) {
			return ip.String()
		}
	}
	return ""
}

func isPublicIPv4(ip net.IP) bool {
	ip = ip.To4()
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	if ip[0] == 100 && ip[1]&0xC0 == 64 { // 100.64.0.0/10 carrier-grade NAT
		return false
	}
	return true
}
