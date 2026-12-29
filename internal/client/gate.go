package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// The app gate ties the AI agent's access to the live-view app: while the gate is on, every call
// to a VDS from the MCP server is refused (no connection is even opened) unless the VdsBridge app
// is running on this PC. Closing the app closes the door; the app itself is exempt (its Source is
// "viewer").
//
// Like the Stop button this is a guardrail against a misbehaving agent, not a security boundary:
// a program running as the same Windows user could fake the app's presence or edit the setting.

// CodeAppClosed is the APIError code of a call refused by the gate.
const CodeAppClosed = "app_closed"

const settingsFile = "settings.json"

type settings struct {
	Gate *bool `json:"gate,omitempty"`
}

// GateEnvOff reports whether the environment variable VDS_GATE disables the gate (tests, headless
// machines).
func GateEnvOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("VDS_GATE"))) {
	case "0", "off", "false", "no":
		return true
	}
	return false
}

// GateEnabled reports whether VDS access requires the app to be open. The default is on; VDS_GATE=0
// or the "Uygulama kilidi" setting in the app turn it off. An unreadable settings file keeps it on.
func GateEnabled(home string) bool {
	if GateEnvOff() {
		return false
	}
	b, err := os.ReadFile(filepath.Join(home, settingsFile))
	if err != nil {
		return true
	}
	var s settings
	if json.Unmarshal(b, &s) != nil {
		return true
	}
	return s.Gate == nil || *s.Gate
}

// SetGate stores the gate setting in the client home.
func SetGate(home string, on bool) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(settings{Gate: &on}, "", "  ")
	tmp := filepath.Join(home, settingsFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(home, settingsFile))
}

// AppGate returns the check that Store.Gate expects for a client home. source is the front-end
// that makes the call ("cli", "mcp", "viewer").
func AppGate(home string) func(source string) error {
	return func(source string) error {
		if source == "viewer" || !GateEnabled(home) || ViewerOpen(home) {
			return nil
		}
		return &APIError{Code: CodeAppClosed, Msg: "VdsBridge uygulaması kapalı, bu yüzden VDS erişimi de kapalı. " +
			"Başlat menüsünden ya da masaüstünden \"VdsBridge\"i açın. Bu kilidi kaldırmak için uygulamada Ayarlar > Uygulama kilidi."}
	}
}

// viewerMutexName is the per-user, per-client-home kernel object that exists while the app runs.
func viewerMutexName(home string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(home))))
	return `Local\VdsBridgeViewer-` + hex.EncodeToString(sum[:8])
}
