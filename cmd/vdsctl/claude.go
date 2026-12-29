package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"vdsbridge/internal/winx"
	"vdsbridge/skill"
)

// Connecting Claude (or another MCP client) to this PC's MCP server, and installing the skill file.
// Nothing here changes a configuration by itself: the app shows the exact command and runs it only
// when the person presses the button.

const mcpServerName = "vdsbridge"

// mcpExe is the program an MCP client should start: the installed copy once there is one.
func mcpExe() string {
	if _, err := os.Stat(installedExe()); err == nil {
		return installedExe()
	}
	self, err := os.Executable()
	if err != nil {
		return installedExe()
	}
	return self
}

// agentSnippet is the configuration of one MCP client, as shown on the settings page.
type agentSnippet struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Note  string `json:"note"`
	Text  string `json:"text"`
}

func claudeAddLine(exe string) string {
	return fmt.Sprintf("claude mcp add --scope user %s -- \"%s\" mcp", mcpServerName, exe)
}

func agentSnippets(exe string) []agentSnippet {
	pj := func(v any) string { b, _ := json.MarshalIndent(v, "", "  "); return string(b) }
	entry := map[string]any{"command": exe, "args": []string{"mcp"}}
	servers := pj(map[string]any{"mcpServers": map[string]any{mcpServerName: entry}})
	q, _ := json.Marshal(exe) // a JSON string is also a valid TOML basic string
	return []agentSnippet{
		{"claude-code", "Claude Code", "Aşağıdaki düğmeyle ekleyin ya da bu komutu bir terminalde bir kez çalıştırın.", claudeAddLine(exe)},
		{"claude-desktop", "Claude Desktop", `%APPDATA%\Claude\claude_desktop_config.json dosyasındaki "mcpServers" nesnesine ekleyip Claude Desktop'ı yeniden başlatın.`, servers},
		{"cursor", "Cursor", "~/.cursor/mcp.json (ya da proje için .cursor/mcp.json) dosyasına ekleyin.", servers},
		{"vscode", "VS Code", "Projedeki .vscode/mcp.json dosyasına ekleyin.",
			pj(map[string]any{"servers": map[string]any{mcpServerName: map[string]any{"type": "stdio", "command": exe, "args": []string{"mcp"}}}})},
		{"gemini", "Gemini CLI", `~/.gemini/settings.json dosyasındaki "mcpServers" nesnesine ekleyin.`, servers},
		{"codex", "Codex", "~/.codex/config.toml dosyasına ekleyin.",
			fmt.Sprintf("[mcp_servers.%s]\ncommand = %s\nargs = [\"mcp\"]", mcpServerName, q)},
	}
}

// findClaude locates the Claude Code command. The app is started from the Start menu, whose PATH
// can lack the folders a shell profile adds, so the usual install places are checked too.
func findClaude() (string, error) {
	if p, err := exec.LookPath("claude"); err == nil {
		return p, nil
	}
	var tries []string
	if h, err := os.UserHomeDir(); err == nil {
		tries = append(tries, filepath.Join(h, ".local", "bin", "claude.exe"))
	}
	if ad := os.Getenv("APPDATA"); ad != "" {
		tries = append(tries, filepath.Join(ad, "npm", "claude.cmd"))
	}
	for _, p := range tries {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("\"claude\" komutu bu bilgisayarda bulunamadı")
}

// claudeAdd runs `claude mcp add` for exe. The caller has shown that command and got a yes.
func claudeAdd(ctx context.Context, exe string) (string, error) {
	cl, err := findClaude()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cl, "mcp", "add", "--scope", "user", mcpServerName, "--", exe, "mcp")
	winx.NoWindow(cmd)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return "", fmt.Errorf("claude mcp add başarısız: %s", text)
	}
	return text, nil
}

// ---- skill file ----

func defaultSkillDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "skills", skill.Name), nil
}

// skillState is "missing", "current" or "different" (maybe the person's own edit).
func skillState(dir string) string {
	old, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	switch {
	case err != nil:
		return "missing"
	case bytes.Equal(old, skill.SkillMD):
		return "current"
	}
	return "different"
}

// skillInstall writes SKILL.md. A different file that is already there is replaced only with force;
// without it needsConfirm is true and nothing is changed.
func skillInstall(dir string, force bool) (needsConfirm bool, err error) {
	switch skillState(dir) {
	case "current":
		return false, nil
	case "different":
		if !force {
			return true, nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	return false, os.WriteFile(filepath.Join(dir, "SKILL.md"), skill.SkillMD, 0o644)
}
