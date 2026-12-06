// vdsctl is the PC side of VdsBridge: it pairs with a VDS, runs the MCP server that Claude
// (and other agents) talk to, and offers the same abilities as plain commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"vdsbridge/internal/client"
	"vdsbridge/internal/consolex"
	"vdsbridge/internal/proto"
)

const usageText = `vdsctl %s: VDS köprüsünün PC tarafı (Claude MCP sunucusu ve komut satırı)

Kurulum:
  vdsctl                      (çift tıklama) Kurulum sihirbazı ve menü
  vdsctl install [--dir klasör] [--no-path] [--no-shortcuts] [--no-register]
                              Kendini %%LOCALAPPDATA%%\Programs\VdsBridge içine kurar (yönetici gerekmez)
  vdsctl uninstall [--purge --yes]
  vdsctl skill install [--dir klasör] [--force]   Claude beceri dosyasını (skill) kurar

Eşleştirme:
  vdsctl pair <vdsb1....> [--name ad] [--rdp-host IP] [--default]
                              VDS'te 'vdsagent pair' ile alınan dizeyle eşleşir
  vdsctl list                 Eşleşmiş VDS'ler
  vdsctl default <ad>         Varsayılan VDS
  vdsctl remove <ad>          Eşleşmeyi bu PC'den siler (VDS tarafı için: vdsagent revoke)

Kullanım:
  vdsctl ping                 Bağlantı ve gecikme
  vdsctl status               VDS durumu, masaüstü oturumları
  vdsctl wake [--no-rdp] [--wait 2m]   Masaüstünü uyandırır (kopuk oturumu konsola bağlar, gerekirse RDP ile oturum açar)
  vdsctl wake --save-credentials --user <kullanıcı>
                              RDP kimlik bilgisini Windows'a kaydeder (parolayı Windows sorar; bu program görmez)
  vdsctl exec [--shell powershell|pwsh|cmd] [--cwd yol] [--timeout 120] [--system] [--bg] <komut...>
  vdsctl ls [yol]             VDS'te dizin listesi (boş = sürücüler)
  vdsctl put <yerel> <uzak> [--overwrite]    Dosya/klasör gönder
  vdsctl get <uzak> <yerel> [--overwrite]    Dosya/klasör indir
  vdsctl shot [-o dosya.png] [--max-edge 1568] [--monitor n] [--format png|jpeg]

Canlı izleme (yalnızca izler; fare ve klavye göndermez):
  vdsctl view [--record] [--fps 3] [--quality low|mid|high] [--no-open] [--port n]
                              VDS ekranını, Claude'un fare imlecini ve işlemlerini bir pencerede gösterir;
                              pencerede "Durdur" düğmesi (Claude'un işlemlerini keser) ve oturum kaydı vardır
  vdsctl view --replay <kayıt klasörü>   Kaydedilmiş bir oturumu oynatır
  vdsctl view --gui           Konsolsuz, uygulama gibi açılır (Başlat menüsü/masaüstü kısayolu bunu kullanır)

Uygulama kilidi (varsayılan AÇIK):
  İzleme uygulaması ("VdsBridge Canlı İzleyici") kapalıyken Claude (MCP) ve bu komut satırı VDS'e bağlanamaz;
  uygulamayı kapatmak bağlantıyı da kapatır.
  vdsctl gate [status|on|off]   Kilidi gösterir / açar / kaldırır ("off" yalnızca kendi konsolunuzda, elle onayla)

Ajanlar:
  vdsctl mcp                stdio MCP sunucusu (ajanın başlattığı süreç)
  vdsctl mcp-config <claude-code|claude-desktop|codex|gemini|cursor|vscode|json>
                              Hazır yapılandırma parçasını yazar (hiçbir şeyi kendisi kaydetmez)

Ortak seçenek: -s <ad> (birden çok VDS varsa)   Ortam: VDSBRIDGE_CLIENT_HOME, VDS_LOCAL_ROOTS, VDS_AUTO_WAKE=0, VDS_GATE=0 (kilidi kapatır; test/başsız makineler)
`

func main() {
	consolex.UTF8()
	if len(os.Args) < 2 {
		if consolex.Interactive() { // double-click or a typed "vdsctl": guided setup and menu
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
	case "install":
		err = cmdInstall(args)
	case "uninstall":
		err = cmdUninstall(args)
	case "skill":
		err = cmdSkill(args)
	case "pair":
		err = cmdPair(args)
	case "list", "ls-servers":
		err = cmdList(args)
	case "default":
		err = cmdDefault(args)
	case "remove", "rm":
		err = cmdRemove(args)
	case "ping":
		err = cmdPing(args)
	case "status":
		err = cmdStatus(args)
	case "wake":
		err = cmdWake(args)
	case "exec":
		err = cmdExec(args)
	case "ls":
		err = cmdLs(args)
	case "put":
		err = cmdPut(args)
	case "get":
		err = cmdGet(args)
	case "shot":
		err = cmdShot(args)
	case "view":
		err = cmdView(args)
	case "gate":
		err = cmdGate(args)
	case "mcp":
		err = cmdMCP(args)
	case "mcp-config":
		err = cmdMCPConfig(args)
	case "version", "--version", "-v":
		fmt.Printf("vdsctl %s (%s/%s, %s)\n", proto.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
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
		var ee exitError
		if errors.As(err, &ee) {
			os.Exit(int(ee))
		}
		fmt.Fprintln(os.Stderr, "hata:", err)
		os.Exit(1)
	}
}

func usage() { fmt.Printf(usageText, proto.Version) }

// exitError carries a process exit code that is not a failure of vdsctl itself (e.g. the remote command's).
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("çıkış kodu %d", int(e)) }

// store opens the profile store with the app gate (see client.AppGate) attached to its clients.
func store() *client.Store {
	st := client.OpenStore(client.ClientHome())
	st.Gate = client.AppGate(st.Dir)
	return st
}

// newFS makes a flag set with the shared -s option.
func newFS(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	srv := fs.String("s", "", "VDS adı (birden çok eşleşme varsa)")
	return fs, srv
}

// parseInterspersed lets flags come after positional arguments ("vdsctl put a b --overwrite").
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func ctxSignal() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

// open resolves the profile (explicit name, only one, or the default) and builds a client.
func open(name string) (*client.Client, string, error) {
	st := store()
	profiles, def, err := st.List()
	if err != nil {
		return nil, "", err
	}
	if len(profiles) == 0 {
		return nil, "", errors.New("eşleşmiş VDS yok: VDS'te 'vdsagent pair' çalıştırıp çıkan dizeyle 'vdsctl pair <dize>' yapın")
	}
	if name == "" {
		switch {
		case len(profiles) == 1:
			name = profiles[0].Name
		case def != "":
			name = def
		default:
			var names []string
			for _, p := range profiles {
				names = append(names, p.Name)
			}
			return nil, "", fmt.Errorf("birden çok VDS var, -s ile seçin: %s", strings.Join(names, ", "))
		}
	}
	c, err := st.Open(name)
	return c, name, err
}

func human(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "KiB", "MiB", "GiB", "TiB"} {
		if f < 1024 || u == "TiB" {
			if u == "B" {
				return fmt.Sprintf("%d B", n)
			}
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return fmt.Sprint(n)
}

// progressPrinter prints a transfer's progress to stderr at most once a second.
func progressPrinter() client.Progress {
	var last time.Time
	return func(done, total int64) {
		if time.Since(last) < time.Second && done != total {
			return
		}
		last = time.Now()
		if total > 0 {
			fmt.Fprintf(os.Stderr, "\r  %s / %s (%d%%)   ", human(done), human(total), done*100/total)
		} else {
			fmt.Fprintf(os.Stderr, "\r  %s   ", human(done))
		}
	}
}
