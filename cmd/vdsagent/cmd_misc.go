package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, splitList(v)...); return nil }

func cmdPair(args []string) error {
	fs, home := newFS("pair")
	ttl := fs.Duration("ttl", 0, "geçerlilik süresi (varsayılan: yapılandırmadaki pair_ttl_minutes, 10 dk)")
	port := fs.Int("port", 0, "eşleştirme dizesindeki port (varsayılan: dinleme portu)")
	var hosts listFlag
	fs.Var(&hosts, "host", "istemcinin bağlanacağı IP/alan adı (birden çok kez verilebilir)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return printPairing(*home, *ttl, hosts, *port, false)
}

func printPairing(home string, ttl time.Duration, hosts []string, port int, afterInstall bool) error {
	s, b, err := agent.MakePairBundle(home, ttl, hosts)
	if err != nil {
		return needAdminHint(err)
	}
	if port > 0 {
		b.Port = port
		if s, err = proto.EncodePair(b); err != nil {
			return err
		}
	}
	cfg, _ := agent.LoadConfig(agent.ConfigPath(home))
	exp := ttl
	if exp <= 0 {
		exp = time.Duration(cfg.PairTTLMinutes) * time.Minute
	}
	fmt.Printf("Eşleştirme dizesi (%s geçerli, tek kullanımlık):\n\n%s\n\n", exp, s)
	fmt.Println("Kendi bilgisayarınızda VdsBridge uygulamasını açın ve bu dizeyi \"VDS ile eşleş\" alanına yapıştırın.")
	fmt.Println()
	fmt.Printf("Adresler: %s (port %d)\n", strings.Join(b.Hosts, ", "), b.Port)
	fmt.Printf("CA parmak izi: %s\n", b.FP)
	if cfg.PublicHost == "" && onlyPrivate(b.Hosts) {
		fmt.Println("\nNOT: Dışarıdan erişilecek IP/alan adı bilinmiyor. VDS'in genel IP'sini şöyle ekleyin:")
		fmt.Println("  vdsagent config set public_host <IP-veya-alan-adı>   ve sonra   vdsagent pair")
	}
	if afterInstall {
		fmt.Printf("\nSağlayıcınızın web panelinde de güvenlik duvarı varsa TCP %d girişine izin verin.\n", b.Port)
		fmt.Println("Kontrol için: vdsagent doctor")
	}
	return nil
}

func onlyPrivate(hosts []string) bool {
	for _, h := range hosts {
		ip := net.ParseIP(h)
		if ip == nil {
			return false // a DNS name
		}
		if !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			return false
		}
	}
	return true
}

func cmdClients(args []string) error {
	fs, home := newFS("clients")
	if err := fs.Parse(args); err != nil {
		return err
	}
	reg, err := pki.OpenRegistry(agent.RegistryPath(*home))
	if err != nil {
		return needAdminHint(err)
	}
	list := reg.List()
	if len(list) == 0 {
		fmt.Println("yetkili istemci yok (vdsagent pair ile ekleyin)")
		return nil
	}
	fmt.Printf("%-20s %-18s %-17s %-17s %s\n", "AD", "PARMAK İZİ", "EŞLEŞME", "SON GÖRÜLME", "SON IP")
	for _, c := range list {
		last := "-"
		if !c.LastSeen.IsZero() {
			last = c.LastSeen.Local().Format("02.01.06 15:04")
		}
		fmt.Printf("%-20s %-18s %-17s %-17s %s\n", c.Name, c.FP[:16], c.Issued.Local().Format("02.01.06 15:04"), last, c.LastIP)
	}
	return nil
}

func cmdRevoke(args []string) error {
	fs, home := newFS("revoke")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("kullanım: vdsagent revoke <istemci-adı|parmak-izi>")
	}
	reg, err := pki.OpenRegistry(agent.RegistryPath(*home))
	if err != nil {
		return needAdminHint(err)
	}
	n := reg.Remove(fs.Arg(0))
	if n == 0 {
		return fmt.Errorf("%q ile eşleşen istemci yok (vdsagent clients)", fs.Arg(0))
	}
	fmt.Printf("%d istemcinin erişimi kaldırıldı (çalışan servis anında uygular)\n", n)
	return nil
}

// cmdPause / cmdResume flip the pause switch (control.json) from the VDS itself. A running
// service notices within half a second, cancels the calls in flight and refuses new ones.
func cmdPause(args []string) error {
	fs, home := newFS("pause")
	reason := fs.String("reason", "", "görüntüleyicide ve Claude'a gösterilecek neden")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := agent.WriteControl(*home, proto.ControlState{Paused: true, Reason: *reason, By: "vdsagent (VDS'te)", Since: time.Now().Format(time.RFC3339)}); err != nil {
		return needAdminHint(err)
	}
	fmt.Println("Claude'un erişimi durduruldu: çalışan çağrılar iptal edilir, yenileri reddedilir. Açmak için: vdsagent resume")
	return nil
}

func cmdResume(args []string) error {
	fs, home := newFS("resume")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := agent.WriteControl(*home, proto.ControlState{}); err != nil {
		return needAdminHint(err)
	}
	fmt.Println("Claude'un erişimi yeniden açıldı.")
	return nil
}

func cmdConfig(args []string) error {
	fs, home := newFS("config")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := agent.ConfigPath(*home)
	rest := fs.Args()
	cfg, err := agent.LoadConfig(path)
	if err != nil {
		return err
	}
	switch {
	case len(rest) == 0:
		b, _ := json.MarshalIndent(cfg, "", "  ")
		fmt.Println(string(b))
	case rest[0] == "path":
		fmt.Println(path)
	case rest[0] == "set" && len(rest) >= 3:
		if err := agent.SetKey(&cfg, rest[1], strings.Join(rest[2:], " ")); err != nil {
			return err
		}
		if err := agent.SaveConfig(path, cfg); err != nil {
			return needAdminHint(err)
		}
		fmt.Printf("%s güncellendi. Çalışan servis ayarı birkaç saniye içinde okur;", rest[1])
		if strings.HasPrefix(rest[1], "listen") || rest[1] == "public_host" {
			fmt.Print(" bu anahtar için servisi yeniden başlatın (vdsagent restart).")
		}
		fmt.Println()
	default:
		return errors.New("kullanım: vdsagent config | config path | config set <anahtar> <değer>")
	}
	return nil
}

func cmdLogs(args []string) error {
	fs, home := newFS("logs")
	n := fs.Int("n", 50, "son kaç satır")
	audit := fs.Bool("audit", false, "denetim günlüğü (kim ne yaptı)")
	follow := fs.Bool("f", false, "yeni satırları izle")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name := "agent.log"
	if *audit {
		name = "audit.log"
	}
	path := filepath.Join(agent.LogDir(*home), name)
	lines, size, err := tailLines(path, *n)
	if err != nil {
		return needAdminHint(err)
	}
	for _, l := range lines {
		fmt.Println(l)
	}
	for *follow {
		time.Sleep(700 * time.Millisecond)
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		if st.Size() < size { // rotated
			size = 0
		}
		if st.Size() == size {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		f.Seek(size, 0)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			fmt.Println(sc.Text())
		}
		size = st.Size()
		f.Close()
	}
	return nil
}

func tailLines(path string, n int) ([]string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	st, _ := f.Stat()
	var ring []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		ring = append(ring, sc.Text())
		if len(ring) > n {
			ring = ring[1:]
		}
	}
	return ring, st.Size(), nil
}

var _ = flag.ErrHelp
