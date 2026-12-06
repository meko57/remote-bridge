package main

import (
	"errors"
	"fmt"
	"os"

	"vdsbridge/internal/client"
	"vdsbridge/internal/consolex"
)

// cmdGate shows or changes the app gate: while it is on, Claude (MCP) and the CLI can reach a VDS
// only while the live-view app is open.
func cmdGate(args []string) error {
	home := client.ClientHome()
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "status", "":
		on := client.GateEnabled(home)
		fmt.Println("Uygulama kilidi:", onOff(on))
		if os.Getenv("VDS_GATE") == "0" {
			fmt.Println("  (VDS_GATE=0 ortam değişkeni bu süreçte kilidi devre dışı bırakıyor)")
		}
		if on {
			fmt.Println("  Claude ve komut satırı, yalnızca \"VdsBridge Canlı İzleyici\" açıkken VDS'e bağlanabilir.")
		} else {
			fmt.Println("  Claude ve komut satırı, izleme uygulaması kapalıyken de VDS'e bağlanabilir.")
		}
		fmt.Println("İzleme uygulaması şu an:", map[bool]string{true: "AÇIK", false: "KAPALI"}[client.ViewerOpen(home)])
		return nil
	case "on":
		if err := client.SetGate(home, true); err != nil {
			return err
		}
		fmt.Println("Uygulama kilidi AÇIK: izleme uygulaması kapalıyken VDS erişimi kapalıdır.")
		return nil
	case "off":
		// Only a person at a console may lift the interlock; an agent running commands has no console.
		if !consolex.Interactive() {
			return errors.New("kilidi yalnızca kendi konsolunuzda, soruyu elle yanıtlayarak kapatabilirsiniz (bir ajan bunu yapamaz)")
		}
		if !consolex.NewPrompter().Confirm("Kilit kapatılsın mı? Claude, izleme uygulaması kapalıyken de VDS'e erişebilir.", false) {
			fmt.Println("Vazgeçildi.")
			return nil
		}
		if err := client.SetGate(home, false); err != nil {
			return err
		}
		fmt.Println("Uygulama kilidi KAPALI.")
		return nil
	}
	return errors.New("kullanım: vdsctl gate [status|on|off]")
}

func onOff(b bool) string {
	if b {
		return "AÇIK"
	}
	return "KAPALI"
}
