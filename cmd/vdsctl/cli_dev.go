//go:build devcli

// A console tool for the project's own tests and for troubleshooting a pairing. It is NOT part of
// the releases and not what users get: build it with `go build -tags devcli`. The app gate applies
// to it like to the MCP server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"vdsbridge/internal/client"
	"vdsbridge/internal/consolex"
	"vdsbridge/internal/viewer"
)

const devUsage = `vdsctl (geliştirici derlemesi): pair list default remove ping status wake exec ls put get shot view mcp version
Ortak seçenek: -s <ad>.  view: yalnızca adresi yazar (--no-open), pencere açmaz.`

func init() { devMain = runDev }

// runDev handles the console commands; anything else falls through to the normal program.
func runDev(args []string) bool {
	if len(args) == 0 {
		return false
	}
	consolex.UTF8()
	commands := map[string]func([]string) error{
		"pair": cmdPair, "list": cmdList, "default": cmdDefault, "remove": cmdRemove, "ping": cmdPing,
		"status": cmdStatus, "wake": cmdWake, "exec": cmdExec, "ls": cmdLs, "put": cmdPut, "get": cmdGet,
		"shot": cmdShot, "view": cmdView,
		"help": func([]string) error { fmt.Println(devUsage); return nil },
	}
	run, ok := commands[args[0]]
	if !ok {
		return false
	}
	err := run(args[1:])
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		var ee exitError
		if errors.As(err, &ee) {
			os.Exit(int(ee))
		}
		fmt.Fprintln(os.Stderr, "hata:", err)
		os.Exit(1)
	}
	return true
}

// cmdView serves the live view without a window and prints its address. While it runs it holds the
// app lock, like the app.
func cmdView(args []string) error {
	fs, srv := newFS("view")
	fps := fs.Float64("fps", 3, "saniyedeki en çok kare")
	port := fs.Int("port", 0, "yerel port (0 = rastgele)")
	record := fs.Bool("record", false, "oturumu kaydet")
	recDir := fs.String("record-dir", "", "kayıt klasörü")
	replay := fs.String("replay", "", "bu kayıt klasörünü oynat")
	fs.Bool("no-open", true, "pencere açılmaz (her zaman)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	ctx, stop := ctxSignal()
	defer stop()
	opt := viewer.Options{FPS: *fps, Record: *record, RecordDir: *recDir}
	if *replay != "" {
		if _, err := viewer.ReplayInfo(*replay); err != nil {
			return err
		}
		opt.ReplayDir, opt.Name = *replay, filepath.Base(*replay)
	} else {
		c, name, err := open(*srv)
		if err != nil {
			return err
		}
		defer c.Close()
		opt.Client, opt.Name = c, name
		release, _, err := client.HoldViewerLock(client.ClientHome())
		if err != nil {
			return err
		}
		defer release()
	}
	v, err := viewer.New(opt)
	if err != nil {
		return err
	}
	ln, err := v.Listen(*port)
	if err != nil {
		return err
	}
	fmt.Println("Adres (yalnızca bu PC'de, bu çalışma boyunca geçerli):")
	fmt.Println("  " + v.URL())
	return v.Run(ctx, ln)
}

// exitError carries a process exit code that is not a failure of vdsctl itself (the remote command's).
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("çıkış kodu %d", int(e)) }

// newFS makes a flag set with the shared -s option.
func newFS(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	srv := fs.String("s", "", "VDS adı (birden çok eşleşme varsa)")
	return fs, srv
}

// parseInterspersed lets flags come after positional arguments ("put a b --overwrite").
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
		return nil, "", errors.New("eşleşmiş VDS yok: VDS'te 'vdsagent pair' çalıştırıp çıkan dizeyle eşleşin")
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
