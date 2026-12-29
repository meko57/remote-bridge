// vdsctl.exe is the PC side of VdsBridge: the VdsBridge app (installer, pairing, live view,
// settings) and the MCP server that Claude and other agents talk to. Release builds are Windows
// GUI programs that never open a console window; there is no user-facing command line. (The build
// tag "devcli" adds a console tool for tests and troubleshooting, see cli_dev.go.)
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"

	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/winx"
)

const appTitle = "VdsBridge"

// devMain is set by the devcli build only. It handles console commands and reports whether it did.
var devMain func(args []string) bool

func main() {
	args := os.Args[1:]
	if devMain != nil && devMain(args) {
		return
	}
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "mcp": // started by Claude (or another MCP client) with pipes on stdin/stdout
		if err := cmdMCP(args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "hata:", err)
			os.Exit(1)
		}
	case "version", "--version": // for scripts: visible only when the output is redirected
		fmt.Printf("vdsctl %s (%s/%s, %s)\n", proto.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	case "uninstall": // the entry in Windows' "Installed apps"
		uninstallDialog()
	case "replay": // started by the app to play a recording in a window of its own
		if len(args) > 1 {
			showError(runReplay(args[1]))
		}
	default:
		// no argument (shortcut, double click), "setup" (the one-line installer) and the
		// arguments of older shortcuts ("view --gui") all open the app
		showError(runApp(cmd == "setup"))
	}
}

func showError(err error) {
	if err != nil {
		winx.MessageBox(appTitle, err.Error(), true)
	}
}

// store opens the profile store with the app gate (see client.AppGate) attached to its clients.
func store() *client.Store {
	st := client.OpenStore(client.ClientHome())
	st.Gate = client.AppGate(st.Dir)
	return st
}
