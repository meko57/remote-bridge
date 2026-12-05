package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/ops"
	"vdsbridge/internal/agent/session"
	"vdsbridge/internal/agent/winsvc"
	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
)

// cmdRun serves in the foreground, in the current user's session, without a service.
// Desktop and exec calls run in-process as this user: handy for trying things out.
func cmdRun(args []string) error {
	fs, home := newFS("run")
	listen := fs.String("listen", "", "dinleme adresi (yapılandırmayı geçersiz kılar)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := agent.LoadConfig(agent.ConfigPath(*home))
	if err != nil {
		return err
	}
	logger := newLogger(*home, true)
	d := ops.New(agent.JobsDir(*home, "user"), cfg.MaxExecOutput)
	srv, err := agent.NewServer(agent.Options{Home: *home, Backend: &ops.Local{D: d}, Logger: logger})
	if err != nil {
		return needAdminHint(err)
	}
	defer srv.Close()
	addr := cfg.Listen
	if *listen != "" {
		addr = *listen
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%s dinlenemiyor: %w (port başka bir şey tarafından kullanılıyor olabilir)", addr, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger.Printf("vdsagent %s: 'run' modu (servis değil); masaüstü ve komutlar bu kullanıcının oturumunda çalışır", proto.Version)
	if reg, err := pki.OpenRegistry(agent.RegistryPath(*home)); err == nil && len(reg.List()) == 0 {
		logger.Printf("henüz eşleşmiş istemci yok: başka bir pencerede 'vdsagent pair' çalıştırın")
	}
	return srv.ServeListener(ctx, ln)
}

// cmdService is the entry point the service control manager starts.
func cmdService(args []string) error {
	fs, home := newFS("service")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !winsvc.IsService() {
		return errors.New("bu komutu servis yöneticisi çalıştırır; elle denemek için 'vdsagent run' kullanın")
	}
	logger := newLogger(*home, false)
	exe, _ := os.Executable()
	mgr := session.NewManager(*home, exe, logger)
	mgr.StatusFile = agent.StatusPath(*home)
	body := func(ctx context.Context) error {
		srv, err := agent.NewServer(agent.Options{Home: *home, Backend: mgr, Sess: session.Control{M: mgr}, Logger: logger})
		if err != nil {
			logger.Printf("sunucu başlatılamadı: %v", err)
			return err
		}
		defer srv.Close()
		mgr.AutoAttach = func() bool { return srv.Config().AutoAttachConsole }
		mgr.Elevated = func() bool { return srv.Config().HelperElevated }
		mgr.AgentUser = func() string { return srv.Config().AgentUser }
		go mgr.Run(ctx)
		logger.Printf("vdsagent %s servis olarak başladı", proto.Version)
		err = srv.Serve(ctx)
		mgr.Stop()
		if err != nil {
			logger.Printf("sunucu durdu: %v", err)
		} else {
			logger.Printf("servis durduruldu")
		}
		return err
	}
	// Run registers with the SCM first so that a failure inside body is reported properly
	return winsvc.Run(proto.ServiceName, body, mgr.OnSessionChange)
}

// cmdHelper runs inside the user's session; the service talks to it over stdin/stdout.
func cmdHelper(args []string) error {
	// stdout carries the protocol: make sure nothing else can write to it
	out := os.Stdout
	os.Stdout = os.Stderr
	fs, home := newFS("helper")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, _ := agent.LoadConfig(agent.ConfigPath(*home))
	d := ops.New(helperJobsDir(*home), cfg.MaxExecOutput)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return ops.RunHelper(ctx, d, os.Stdin, out)
}

// helperJobsDir prefers the shared state folder and falls back to the user's profile when the
// helper runs without the rights to write there (non-elevated token).
func helperJobsDir(home string) string {
	dir := agent.JobsDir(home, "user")
	if err := os.MkdirAll(dir, 0o700); err == nil {
		probe := filepath.Join(dir, ".w")
		if f, err := os.Create(probe); err == nil {
			f.Close()
			os.Remove(probe)
			return dir
		}
	}
	if base, err := os.UserCacheDir(); err == nil {
		return filepath.Join(base, "VdsBridge", "jobs")
	}
	return filepath.Join(os.TempDir(), "VdsBridge-jobs")
}
