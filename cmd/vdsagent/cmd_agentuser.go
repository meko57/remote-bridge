package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/session"
	"vdsbridge/internal/agent/winsvc"
	"vdsbridge/internal/consolex"
)

// A dedicated Windows account for Claude. Every Windows session has exactly one mouse pointer
// and one keyboard focus, so Claude and a person sharing a session fight over both. When the
// agent serves a session of its own account, the two never meet: the person works in their RDP
// session, Claude in "its" session on the console, side by side.

const defaultAgentUser = "VdsClaude"

const agentUserHelp = `Bağımsız Claude oturumu (ayrı Windows hesabı)

  vdsagent agentuser                 Durum
  vdsagent agentuser create [--name VdsClaude] [--standard]
                                     Hesabı oluşturur (rastgele parola, bir kez gösterilir) ve etkinleştirir
                                     --standard: Yöneticiler grubuna eklemez (Claude'un yetkisi sınırlı kalır)
  vdsagent agentuser use <hesap>     Var olan bir hesabı Claude'un oturumu olarak seçer
  vdsagent agentuser off             Eski davranış: ajan en uygun oturumu (sizinkini) kullanır
`

func cmdAgentUser(args []string) error {
	fs, home := newFS("agentuser")
	name := fs.String("name", defaultAgentUser, "oluşturulacak hesabın adı")
	standard := fs.Bool("standard", false, "Yöneticiler grubuna ekleme")
	if err := fs.Parse(reorder(args)); err != nil {
		return err
	}
	rest := fs.Args()
	sub := "status"
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch sub {
	case "status":
		return agentUserStatus(*home)
	case "create":
		if err := requireAdmin(); err != nil {
			return err
		}
		return agentUserCreate(*home, *name, !*standard, nil)
	case "use":
		if len(rest) != 2 {
			return errors.New("kullanım: vdsagent agentuser use <hesap>")
		}
		if err := requireAdmin(); err != nil {
			return err
		}
		return agentUserUse(*home, rest[1])
	case "off":
		if err := requireAdmin(); err != nil {
			return err
		}
		return agentUserSet(*home, "", "Bağımsız oturum kapatıldı: ajan yine en uygun oturumu kullanır (kullanıcı oturumunuzla aynı fare/klavye).")
	default:
		fmt.Print(agentUserHelp)
		return errors.New("bilinmeyen alt komut: " + sub)
	}
}

// reorder lets "--name x" come after the sub-command ("agentuser create --name x").
func reorder(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && (a == "--name" || a == "-name" || a == "--home" || a == "-home") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func agentUserSet(home, user, msg string) error {
	cfg, err := agent.LoadConfig(agent.ConfigPath(home))
	if err != nil {
		return err
	}
	cfg.AgentUser = user
	if err := agent.SaveConfig(agent.ConfigPath(home), cfg); err != nil {
		return needAdminHint(err)
	}
	fmt.Println(msg)
	return nil
}

func agentUserUse(home, user string) error {
	if err := winsvc.ValidUserName(strings.TrimPrefix(user, `.\`)); err != nil {
		return err
	}
	bare := user
	if i := strings.LastIndexByte(bare, '\\'); i >= 0 {
		bare = bare[i+1:]
	}
	if !winsvc.UserExists(bare) {
		fmt.Printf("UYARI: %q adlı yerel hesap bulunamadı (etki alanı hesabı olabilir); yine de ayarlandı.\n", bare)
	}
	return agentUserSet(home, user, fmt.Sprintf("Claude artık %q hesabının oturumunda çalışacak; diğer kullanıcıların oturumlarına dokunulmaz.\n"+
		"Bu hesapla Uzak Masaüstü'nden bir kez girip pencereyi kapatın (X); oturum otomatik olarak VDS konsoluna taşınır.", user))
}

func agentUserStatus(home string) error {
	cfg, err := agent.LoadConfig(agent.ConfigPath(home))
	if err != nil {
		return err
	}
	if cfg.AgentUser == "" {
		fmt.Println("Bağımsız Claude oturumu: KAPALI (ajan en uygun oturumu kullanır; siz bağlıyken fare/klavye ortaktır)")
		fmt.Println("Açmak için: vdsagent agentuser create")
		return nil
	}
	fmt.Printf("Bağımsız Claude oturumu: AÇIK, hesap %q\n", cfg.AgentUser)
	bare := cfg.AgentUser
	if i := strings.LastIndexByte(bare, '\\'); i >= 0 {
		bare = bare[i+1:]
	}
	if winsvc.UserExists(bare) {
		fmt.Println("  hesap:   var")
	} else {
		fmt.Println("  hesap:   BULUNAMADI (vdsagent agentuser create)")
	}
	list, err := session.ListSessions()
	if err != nil {
		return err
	}
	mine := session.FilterUser(list, cfg.AgentUser)
	if len(mine) == 0 {
		fmt.Println("  oturum:  yok: bu hesapla Uzak Masaüstü'nden bir kez girip pencereyi kapatın (X)")
	}
	for _, s := range mine {
		fmt.Printf("  oturum:  %d, %s (%s)\n", s.ID, s.State, s.Station)
	}
	return nil
}

// agentUserCreate makes the account, shows the one-time password and switches the agent over.
// p, when given, is used for the explanatory text (wizard); otherwise it prints directly.
func agentUserCreate(home, name string, admin bool, p *consolex.Prompter) error {
	if err := winsvc.ValidUserName(name); err != nil {
		return err
	}
	pw, err := genPassword(20)
	if err != nil {
		return err
	}
	existed, err := winsvc.CreateUser(name, pw, "VdsBridge: Claude'un ayrı oturumu", admin)
	if err != nil {
		return err
	}
	if existed {
		fmt.Printf("%q hesabı zaten var; parolasına ve gruplarına dokunmadım.\n", name)
		fmt.Printf("Parolasını bilmiyorsanız:  net user %s *   (yeni parola sorar)\n\n", name)
	} else {
		role := "Yöneticiler grubunda (Claude tam yetkili)"
		if !admin {
			role = "standart kullanıcı (Claude yönetici işlemi yapamaz)"
		}
		fmt.Printf("Hesap oluşturuldu: %s, %s; Uzak Masaüstü Kullanıcıları grubunda.\n", name, role)
		fmt.Println()
		fmt.Println("  ┌──────────────────────────────────────────────────────────┐")
		fmt.Printf("  │  Kullanıcı: %-44s │\n", name)
		fmt.Printf("  │  Parola:    %-44s │\n", pw)
		fmt.Println("  └──────────────────────────────────────────────────────────┘")
		fmt.Println("  Parola yalnızca şimdi gösterilir, hiçbir yere kaydedilmez. Bu hesapla yalnızca bir kez")
		fmt.Println("  Uzak Masaüstü'nden girmeniz gerekir; isterseniz sonra  net user " + name + " *  ile değiştirebilirsiniz.")
		fmt.Println()
	}
	if err := agentUserSet(home, name, fmt.Sprintf("Claude artık %q hesabının oturumunda çalışacak (agent_user ayarlandı).", name)); err != nil {
		return err
	}
	fmt.Println()
	fmt.Println("Son adım (yalnızca bir kez):")
	fmt.Printf("  1. Kendi bilgisayarınızda Uzak Masaüstü Bağlantısı'nı (mstsc) açın, bu VDS'e %s kullanıcısıyla bağlanın.\n", name)
	fmt.Println("  2. Masaüstü görününce pencereyi X ile kapatın (oturumu KAPATMAYIN, bağlantıyı kesin).")
	fmt.Println("  3. Birkaç saniye sonra ajan bu oturumu VDS konsoluna taşır; Claude orada çalışır.")
	fmt.Println("  Kendi hesabınızla Uzak Masaüstü'ne istediğiniz zaman girebilirsiniz: iki imleç birbirinden bağımsızdır.")
	fmt.Println("  Doğrulama: vdsagent agentuser")
	return nil
}

// genPassword returns a random password that satisfies the usual Windows complexity rules
// (upper, lower, digit, symbol) and leaves out look-alike characters, since a person types it once.
func genPassword(n int) (string, error) {
	const (
		upper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lower  = "abcdefghijkmnpqrstuvwxyz"
		digits = "23456789"
		syms   = "-_+=!?"
	)
	if n < 12 {
		n = 12
	}
	pick := func(set string) (byte, error) {
		i, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[i.Int64()], nil
	}
	all := upper + lower + digits + syms
	out := make([]byte, 0, n)
	for _, set := range []string{upper, lower, digits, syms} {
		c, err := pick(set)
		if err != nil {
			return "", err
		}
		out = append(out, c)
	}
	for len(out) < n {
		c, err := pick(all)
		if err != nil {
			return "", err
		}
		out = append(out, c)
	}
	// shuffle (Fisher-Yates) so the guaranteed characters are not always first
	for i := len(out) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		out[i], out[j.Int64()] = out[j.Int64()], out[i]
	}
	return string(out), nil
}
