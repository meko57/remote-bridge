package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"vdsbridge/internal/proto"
)

// Home is the agent state directory (CA, keys, config, logs, jobs).
func Home() string {
	if h := os.Getenv("VDSBRIDGE_HOME"); h != "" {
		return h
	}
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "VdsBridge")
}

func ConfigPath(home string) string   { return filepath.Join(home, "config.json") }
func RegistryPath(home string) string { return filepath.Join(home, "authorized.json") }
func TokensPath(home string) string   { return filepath.Join(home, "pair_tokens.json") }
func StatusPath(home string) string   { return filepath.Join(home, "status.json") }
func LogDir(home string) string       { return filepath.Join(home, "logs") }
func JobsDir(home, who string) string { return filepath.Join(home, "jobs-"+who) }

type Config struct {
	Listen            string         `json:"listen"`
	AllowedIPs        []string       `json:"allowed_ips"`
	Features          proto.Features `json:"features"`
	FileRoots         []string       `json:"file_roots"`
	MaxExecOutput     int            `json:"max_exec_output"`
	DefaultRunAs      string         `json:"default_run_as"`
	AutoAttachConsole bool           `json:"auto_attach_console"`
	// AgentUser, when set, is the only Windows account whose desktop session the agent serves
	// and moves to the console. Claude then works in its own session, with its own mouse
	// pointer and keyboard focus, and never touches the sessions of other users.
	AgentUser      string `json:"agent_user"`
	HelperElevated bool   `json:"helper_elevated"`
	PairTTLMinutes int    `json:"pair_ttl_minutes"`
	PublicHost     string `json:"public_host"`
}

func DefaultConfig() Config {
	return Config{
		Listen:            fmt.Sprintf("0.0.0.0:%d", proto.DefaultPort),
		Features:          proto.Features{Exec: true, Files: true, Desktop: true, Clipboard: true},
		MaxExecOutput:     1 << 20,
		DefaultRunAs:      "user",
		AutoAttachConsole: true,
		HelperElevated:    true,
		PairTTLMinutes:    10,
	}
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("%s okunamadı: %w", path, err)
	}
	if cfg.Listen == "" {
		cfg.Listen = DefaultConfig().Listen
	}
	if cfg.PairTTLMinutes <= 0 {
		cfg.PairTTLMinutes = 10
	}
	switch cfg.DefaultRunAs {
	case "user", "system":
	default:
		cfg.DefaultRunAs = "user"
	}
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	b, _ := json.MarshalIndent(cfg, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SetKey sets a config value by (dotted) JSON key, e.g. "features.exec" or "allowed_ips".
func SetKey(cfg *Config, key, value string) error {
	raw, _ := json.Marshal(cfg)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	parts := strings.Split(key, ".")
	cur := m
	for _, p := range parts[:len(parts)-1] {
		next, ok := cur[p].(map[string]any)
		if !ok {
			return fmt.Errorf("bilinmeyen anahtar: %s", key)
		}
		cur = next
	}
	last := parts[len(parts)-1]
	old, ok := cur[last]
	if !ok {
		return fmt.Errorf("bilinmeyen anahtar: %s", key)
	}
	switch old.(type) {
	case bool:
		v, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("true/false bekleniyor")
		}
		cur[last] = v
	case float64:
		v, err := strconv.Atoi(value)
		if err != nil {
			return errors.New("tam sayı bekleniyor")
		}
		cur[last] = v
	case []any, nil:
		var list []string
		for _, s := range strings.Split(value, ",") {
			if s = strings.TrimSpace(s); s != "" {
				list = append(list, s)
			}
		}
		cur[last] = list
	default:
		cur[last] = value
	}
	out, _ := json.Marshal(m)
	var next Config
	if err := json.Unmarshal(out, &next); err != nil {
		return err
	}
	*cfg = next
	return nil
}
