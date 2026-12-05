// vdsagent is the VDS side of VdsBridge: a Windows service that exposes the machine
// (shell, files, desktop) over mutually authenticated TLS 1.3.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/consolex"
	"vdsbridge/internal/proto"
)

const usageText = `vdsagent %s: VDS tarafı ajanı (uçtan uca şifreli Claude/ajan köprüsü)

Kurulum:
  vdsagent                    (bağımsız çift tıklama) Kurulum ve yönetim sihirbazı; yönetici onayını kendisi ister
  vdsagent install [--public-host IP] [--listen 0.0.0.0:47443]
                              Servisi kurar, güvenlik duvarını açar, başlatır, eşleştirme dizesini yazar
  vdsagent uninstall [--purge --yes]
  vdsagent start | stop | restart | status

Eşleştirme ve istemciler:
  vdsagent pair [--ttl 10m]   Yeni eşleştirme dizesi (tek kullanımlık)
  vdsagent clients            Yetkili istemciler
  vdsagent revoke <ad|parmak-izi>   İstemcinin erişimini kaldırır (anında)

Claude'u durdurma (acil durum anahtarı; PC'deki görüntüleyicinin "Durdur" düğmesiyle aynı):
  vdsagent pause [--reason "metin"]   Tüm işlemleri reddeder, çalışanları iptal eder
  vdsagent resume                     Yeniden açar

Bağımsız Claude oturumu (Claude'un fare imleci sizinkinden ayrı olsun):
  vdsagent agentuser [create [--name VdsClaude] [--standard] | use <hesap> | off]

Yönetim:
  vdsagent config [set <anahtar> <değer> | path]
  vdsagent harden [--allow-ip ip,cidr,... | --any]   İzinleri sıkılaştırır, IP kısıtı koyar
  vdsagent doctor             Kurulum ve oturum denetimi
  vdsagent logs [-n 50] [--audit] [-f]
  vdsagent run [--listen addr]   Servis olmadan, bu oturumda çalıştırır (deneme için)
  vdsagent version

Ortak seçenek: --home <klasör>  (varsayılan: %s)
`

func main() {
	consolex.UTF8()
	if len(os.Args) < 2 {
		if consolex.Interactive() { // double-click or a typed "vdsagent": guided setup
			if err := cmdWizard(nil); err != nil {
				fmt.Fprintln(os.Stderr, "hata:", err)
				os.Exit(1)
			}
			return
		}
		usage()
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "setup", "wizard":
		err = cmdWizard(args)
	case "agentuser":
		err = cmdAgentUser(args)
	case "install":
		err = cmdInstall(args)
	case "uninstall":
		err = cmdUninstall(args)
	case "start", "stop", "restart":
		err = cmdControl(cmd, args)
	case "status":
		err = cmdStatus(args)
	case "pair":
		err = cmdPair(args)
	case "clients":
		err = cmdClients(args)
	case "revoke":
		err = cmdRevoke(args)
	case "pause":
		err = cmdPause(args)
	case "resume":
		err = cmdResume(args)
	case "config":
		err = cmdConfig(args)
	case "harden":
		err = cmdHarden(args)
	case "doctor":
		err = cmdDoctor(args)
	case "logs":
		err = cmdLogs(args)
	case "run":
		err = cmdRun(args)
	case "service": // started by the service control manager
		err = cmdService(args)
	case "helper": // started by the service inside the user's session
		err = cmdHelper(args)
	case "version", "--version", "-v":
		fmt.Printf("vdsagent %s (%s/%s, %s)\n", proto.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	case "help", "--help", "-h", "-?":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "bilinmeyen komut: %s\n\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "hata:", err)
		os.Exit(1)
	}
}

func usage() { fmt.Printf(usageText, proto.Version, agent.Home()) }

// newFS creates a flag set with the shared --home option.
func newFS(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	home := fs.String("home", agent.Home(), "durum klasörü")
	return fs, home
}

// newLogger logs to <home>/logs/agent.log and, optionally, to the console.
func newLogger(home string, console bool) *log.Logger {
	w := io.Writer(io.Discard)
	if r, err := agent.NewRotating(filepath.Join(agent.LogDir(home), "agent.log"), 5<<20, 3); err == nil {
		w = r
	}
	if console {
		w = io.MultiWriter(w, os.Stderr)
	}
	return log.New(w, "", log.LstdFlags)
}

func needAdminHint(err error) error {
	if err == nil {
		return nil
	}
	if os.IsPermission(err) || strings.Contains(strings.ToLower(err.Error()), "access is denied") || strings.Contains(err.Error(), "Erişim engellendi") {
		return fmt.Errorf("%w (yönetici olarak çalıştırın: PowerShell'i 'Yönetici olarak çalıştır' ile açın)", err)
	}
	return err
}
