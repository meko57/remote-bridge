package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"

	"vdsbridge/internal/mcp"
	"vdsbridge/internal/memx"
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
	memx.Touch() // give back what starting up needed
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return srv.Serve(ctx, os.Stdin, os.Stdout)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ";") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }
