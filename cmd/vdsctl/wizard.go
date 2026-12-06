package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"vdsbridge/internal/client"
	"vdsbridge/internal/consolex"
	"vdsbridge/internal/proto"
	"vdsbridge/skill"
)

// cmdWizard runs when vdsctl.exe is started without arguments by a person (double-click or a
// typed "vdsctl"): first-run installer, then a small management menu. Everything it does has a
// plain command as well (install, pair, view, mcp-config, skill install, uninstall).
func cmdWizard(args []string) error {
	p := consolex.NewPrompter()
	if consolex.OwnConsole() {
		defer p.Pause("")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Printf("\nVdsBridge (PC tarafı) %s\n", proto.Version)
	fmt.Println(strings.Repeat("=", 40))

	exe := self
	if !runningInstalled() {
		fmt.Printf("\nBu program henüz kurulu değil (şu an çalışan: %s).\n", self)
		fmt.Println("  1) Kur (önerilir): Başlat menüsü, PATH ve Uygulamalar ve özellikler girdisi; yönetici gerekmez")
		fmt.Println("  2) Kurmadan devam et")
		fmt.Println("  0) Çık")
		switch p.Choose("\nSeçiminiz") {
		case "1":
			fmt.Println()
			dst, err := installSelf(installOpts{UserPath: true, Shortcuts: true, Desktop: true, Register: true})
			if err != nil {
				fmt.Println("\nHATA:", err)
				return nil
			}
			exe = dst
			fmt.Println("\nKurulum tamam. Bu pencere kapanınca indirdiğiniz dosyayı silebilirsiniz.")
			wizardFirstRun(p, exe)
		case "2":
		default:
			return nil
		}
	}
	for {
		profiles, _, _ := store().List()
		fmt.Printf("\nEşleşmiş VDS sayısı: %d\n\n", len(profiles))
		fmt.Println("  1) VDS ile eşleş (VDS'te sihirbazın verdiği vdsb1.... dizesini yapıştır)")
		fmt.Println("  2) Bağlantıyı ve VDS durumunu sına")
		fmt.Println("  3) Canlı izleyiciyi aç (Claude'un imleci, işlemler, Durdur; bu pencere kapalıyken Claude VDS'e bağlanamaz)")
		fmt.Println("  4) Claude'a bağla (MCP): Claude Code / Claude Desktop / diğerleri")
		fmt.Println("  5) Claude beceri dosyasını (skill) kur")
		fmt.Println("  6) Kaldır")
		fmt.Println("  0) Çık")
		var err error
		switch p.Choose("\nSeçiminiz") {
		case "1":
			err = wizardPair(p)
		case "2":
			err = wizardCheck(p)
		case "3":
			if client.ViewerOpen(client.ClientHome()) {
				fmt.Println("Canlı izleyici zaten açık.")
			} else if err = startViewerApp(); err == nil {
				fmt.Println("Canlı izleyici ayrı bir pencerede açıldı; pencereyi kapatınca Claude'un VDS erişimi de kapanır.")
			}
		case "4":
			err = wizardClaude(p, exe)
		case "5":
			err = wizardSkill(p)
		case "6":
			if exe == self && !runningInstalled() {
				fmt.Println("Kurulu bir kopya yok, kaldıracak bir şey yok.")
				continue
			}
			if err = cmdUninstall(nil); err == nil {
				return nil
			}
		default:
			return nil
		}
		if err != nil {
			fmt.Println("\nHATA:", err)
		}
	}
}

// wizardCheck tests the connection. While the live-view app is closed the app gate refuses the
// call, so it offers to open the app first.
func wizardCheck(p *consolex.Prompter) error {
	err := cmdPing(nil)
	if client.IsCode(err, client.CodeAppClosed) {
		fmt.Println("İzleme uygulaması kapalı; kilit açıkken VDS'e bu komut satırı da bağlanamaz.")
		if !p.Confirm("Canlı izleyiciyi şimdi açayım mı?", true) {
			return nil
		}
		if err = startViewerApp(); err != nil {
			return err
		}
		err = cmdPing(nil)
	}
	if err != nil {
		return err
	}
	return cmdStatus(nil)
}

// wizardFirstRun walks a new user through the three remaining steps right after installing.
func wizardFirstRun(p *consolex.Prompter, exe string) {
	if profiles, _, _ := store().List(); len(profiles) == 0 {
		fmt.Println()
		if err := wizardPair(p); err != nil {
			fmt.Println("HATA:", err)
		}
	}
	fmt.Println()
	if p.Confirm("Claude'a bağlanma adımına geçilsin mi?", true) {
		if err := wizardClaude(p, exe); err != nil {
			fmt.Println("HATA:", err)
		}
	}
	fmt.Println()
	if p.Confirm("Claude'un bu araçları doğru kullanması için beceri dosyası (skill) kurulsun mu?", true) {
		if err := wizardSkill(p); err != nil {
			fmt.Println("HATA:", err)
		}
	}
	fmt.Println()
	fmt.Println("Önemli: Claude'un VDS'e bağlanabilmesi için \"" + viewerTitle + "\" uygulaması açık olmalı")
	fmt.Println("(Başlat menüsü ya da masaüstü kısayolu). Uygulamayı kapatınca Claude'un erişimi de kapanır.")
}

func wizardPair(p *consolex.Prompter) error {
	fmt.Println("VDS'te kurulum sihirbazının sonunda (veya 'vdsagent pair' ile) 'vdsb1.' ile başlayan bir dize çıkar.")
	s := p.Ask("Dizeyi yapıştırın (boş = sonra)", "")
	if s == "" {
		return nil
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, "vdsctl pair "))
	return cmdPair([]string{s})
}

// wizardClaude connects Claude to the MCP server. It only ever runs `claude mcp add` after the
// person answered "yes" to that exact command in this very run.
func wizardClaude(p *consolex.Prompter, exe string) error {
	fmt.Println("Hangisini kullanıyorsunuz?")
	fmt.Println("  1) Claude Code")
	fmt.Println("  2) Claude Desktop")
	fmt.Println("  3) Başka bir ajan (Codex, Gemini, Cursor, VS Code)")
	switch p.Choose("Seçiminiz") {
	case "1":
		cl, err := exec.LookPath("claude")
		if err != nil {
			fmt.Println("'claude' komutu bulunamadı. Claude Code'u kurduktan sonra şu komutu çalıştırın:")
			return cmdMCPConfig([]string{"claude-code", "--exe", exe})
		}
		fmt.Println("Şu komut çalıştırılacak (Claude Code'a kullanıcı kapsamında bir MCP sunucusu ekler):")
		fmt.Printf("  claude mcp add --scope user %s -- \"%s\" mcp\n", mcpServerName, exe)
		if !p.Confirm("Çalıştırılsın mı?", true) {
			return nil
		}
		cmd := exec.Command(cl, "mcp", "add", "--scope", "user", mcpServerName, "--", exe, "mcp")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("claude mcp add başarısız: %w", err)
		}
		fmt.Println("Eklendi. Claude Code'u yeniden başlatın; '/mcp' ile vdsbridge görünmeli.")
	case "2":
		return cmdMCPConfig([]string{"claude-desktop", "--exe", exe})
	case "3":
		for _, a := range []string{"codex", "gemini", "cursor", "vscode"} {
			fmt.Println()
			if err := cmdMCPConfig([]string{a, "--exe", exe}); err != nil {
				return err
			}
		}
	}
	return nil
}

func wizardSkill(p *consolex.Prompter) error {
	dir, err := defaultSkillDir()
	if err != nil {
		return err
	}
	fmt.Printf("Beceri dosyası şuraya yazılacak: %s\n", filepath.Join(dir, "SKILL.md"))
	if !p.Confirm("Devam edilsin mi?", true) {
		return nil
	}
	return skillInstall(dir, false, p)
}

// ---- vdsctl skill ----

func defaultSkillDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "skills", skill.Name), nil
}

func cmdSkill(args []string) error {
	fs, _ := newFS("skill")
	dir := fs.String("dir", "", "hedef klasör (varsayılan: ~/.claude/skills/vds-bridge)")
	force := fs.Bool("force", false, "farklı bir kopya varsa üzerine yaz")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || pos[0] != "install" {
		return errors.New("kullanım: vdsctl skill install [--dir klasör] [--force]")
	}
	d := *dir
	if d == "" {
		if d, err = defaultSkillDir(); err != nil {
			return err
		}
	}
	return skillInstall(d, *force, nil)
}

// skillInstall writes SKILL.md. An identical file is left alone; a different one is replaced
// only with --force or after the person agrees (p != nil).
func skillInstall(dir string, force bool, p *consolex.Prompter) error {
	dst := filepath.Join(dir, "SKILL.md")
	if old, err := os.ReadFile(dst); err == nil {
		if bytes.Equal(old, skill.SkillMD) {
			fmt.Println("Beceri dosyası zaten güncel:", dst)
			return nil
		}
		if !force && (p == nil || !p.Confirm("Orada farklı bir SKILL.md var (kendi düzenlemeniz olabilir). Üzerine yazılsın mı?", false)) {
			return fmt.Errorf("%s farklı; üzerine yazmak için --force kullanın", dst)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, skill.SkillMD, 0o644); err != nil {
		return err
	}
	fmt.Println("Beceri dosyası kuruldu:", dst)
	return nil
}
