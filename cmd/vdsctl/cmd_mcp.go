package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"vdsbridge/internal/mcp"
	"vdsbridge/internal/proto"
)

// cmdMCP runs the stdio MCP server. stdout carries only protocol messages; logs go to stderr.
func cmdMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	noWake := fs.Bool("no-auto-wake", false, "masaüstü yokken kendiliğinden uyandırmayı kapat (VDS_AUTO_WAKE=0 ile aynı)")
	var roots multi
	fs.Var(&roots, "local-root", "yerel dosya araçlarının erişebileceği klasör (tekrarlanabilir; '*' = her yer)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opt := mcp.Options{
		Store:    store(),
		AutoWake: !*noWake && os.Getenv("VDS_AUTO_WAKE") != "0",
		Version:  proto.Version,
		Log:      log.New(os.Stderr, "vdsctl mcp: ", log.LstdFlags),
	}
	if v := os.Getenv("VDS_LOCAL_ROOTS"); v != "" {
		opt.LocalRoots = mcp.ParseRoots(v)
	}
	if len(roots) > 0 {
		opt.LocalRoots = []string(roots)
	}
	srv := mcp.New(opt)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return srv.Serve(ctx, os.Stdin, os.Stdout)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ";") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

const mcpServerName = "vdsbridge"

func cmdMCPConfig(args []string) error {
	fs := flag.NewFlagSet("mcp-config", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	exe := fs.String("exe", "", "vdsctl.exe yolu (varsayılan: bu program)")
	name := fs.String("name", mcpServerName, "MCP sunucusunun adı")
	var roots multi
	fs.Var(&roots, "local-root", "VDS_LOCAL_ROOTS içine yazılacak klasör (tekrarlanabilir)")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("kullanım: vdsctl mcp-config <claude-code|claude-desktop|codex|gemini|cursor|vscode|json>")
	}
	path := *exe
	if path == "" {
		if path, err = os.Executable(); err != nil {
			return err
		}
	}
	if path, err = filepath.Abs(path); err != nil {
		return err
	}
	env := map[string]string{}
	if len(roots) > 0 {
		env["VDS_LOCAL_ROOTS"] = strings.Join(roots, ";")
	}
	entry := map[string]any{"command": path, "args": []string{"mcp"}}
	if len(env) > 0 {
		entry["env"] = env
	}
	pj := func(v any) string { b, _ := json.MarshalIndent(v, "", "  "); return string(b) }

	switch strings.ToLower(pos[0]) {
	case "claude-code", "claude":
		fmt.Println("# Claude Code (kullanıcı kapsamı: her projede):")
		cmd := fmt.Sprintf("claude mcp add --scope user %s -- \"%s\" mcp", *name, path)
		if len(env) > 0 {
			cmd = fmt.Sprintf("claude mcp add --scope user %s --env VDS_LOCAL_ROOTS=\"%s\" -- \"%s\" mcp", *name, env["VDS_LOCAL_ROOTS"], path)
		}
		fmt.Println(cmd)
		fmt.Println("\n# veya proje kökünde .mcp.json:")
		fmt.Println(pj(map[string]any{"mcpServers": map[string]any{*name: entry}}))
	case "claude-desktop":
		fmt.Printf("# %%APPDATA%%\\Claude\\claude_desktop_config.json içindeki \"mcpServers\" nesnesine ekleyin, sonra Claude Desktop'ı yeniden başlatın:\n")
		fmt.Println(pj(map[string]any{"mcpServers": map[string]any{*name: entry}}))
	case "cursor":
		fmt.Println("# ~/.cursor/mcp.json (veya proje için .cursor/mcp.json):")
		fmt.Println(pj(map[string]any{"mcpServers": map[string]any{*name: entry}}))
	case "gemini":
		fmt.Println("# ~/.gemini/settings.json içindeki \"mcpServers\" nesnesine ekleyin:")
		fmt.Println(pj(map[string]any{"mcpServers": map[string]any{*name: entry}}))
	case "vscode":
		e := map[string]any{"type": "stdio", "command": path, "args": []string{"mcp"}}
		if len(env) > 0 {
			e["env"] = env
		}
		fmt.Println("# .vscode/mcp.json:")
		fmt.Println(pj(map[string]any{"servers": map[string]any{*name: e}}))
	case "codex":
		fmt.Println("# ~/.codex/config.toml:")
		fmt.Printf("[mcp_servers.%s]\ncommand = %s\nargs = [\"mcp\"]\n", *name, tomlStr(path))
		if len(env) > 0 {
			fmt.Printf("[mcp_servers.%s.env]\nVDS_LOCAL_ROOTS = %s\n", *name, tomlStr(env["VDS_LOCAL_ROOTS"]))
		}
		fmt.Printf("\n# veya: codex mcp add %s -- \"%s\" mcp\n", *name, path)
	case "json", "generic":
		fmt.Println(pj(map[string]any{"mcpServers": map[string]any{*name: entry}}))
	default:
		return fmt.Errorf("bilinmeyen ajan %q (claude-code, claude-desktop, codex, gemini, cursor, vscode, json)", pos[0])
	}
	fmt.Fprintln(os.Stderr, "\n(Bu komut hiçbir yapılandırmayı kendisi değiştirmez; parçayı siz ekleyin.)")
	return nil
}

func tomlStr(s string) string {
	b, _ := json.Marshal(s) // a JSON string is a valid TOML basic string for these values
	return string(b)
}
