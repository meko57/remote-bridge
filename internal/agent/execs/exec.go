// Package execs runs shell commands for the agent (and for the session helper),
// with output caps, timeouts and process-tree termination via Job Objects.
package execs

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/proto"
)

const (
	DefaultTimeout   = 120 * time.Second
	MaxTimeout       = 6 * time.Hour
	DefaultMaxOutput = 1 << 20 // 1 MiB per stream
	psPrefix         = "$ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[System.Text.Encoding]::UTF8; $OutputEncoding=[System.Text.Encoding]::UTF8;\n"
	psSuffix         = "\nif ($?) { exit 0 } elseif ($null -ne $LASTEXITCODE -and $LASTEXITCODE -ne 0) { exit $LASTEXITCODE } else { exit 1 }\n"
)

type Spec struct {
	Command   string
	Shell     string
	Cwd       string
	Env       map[string]string
	Timeout   time.Duration
	Stdin     string
	MaxOutput int
	TempDir   string // where long scripts are staged
}

// capBuffer keeps the head and the tail of a stream and drops the middle.
type capBuffer struct {
	mu      sync.Mutex
	headMax int
	tailMax int
	head    bytes.Buffer
	tail    []byte
	dropped int64
}

func newCap(max int) *capBuffer {
	if max <= 0 {
		max = DefaultMaxOutput
	}
	return &capBuffer{headMax: max / 2, tailMax: max - max/2}
}

func (c *capBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if room := c.headMax - c.head.Len(); room > 0 {
		take := room
		if take > len(p) {
			take = len(p)
		}
		c.head.Write(p[:take])
		p = p[take:]
	}
	if len(p) > 0 {
		c.tail = append(c.tail, p...)
		if over := len(c.tail) - c.tailMax; over > 0 {
			c.dropped += int64(over)
			c.tail = append([]byte(nil), c.tail[over:]...)
		}
	}
	return n, nil
}

func (c *capBuffer) String(oemAware bool) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b bytes.Buffer
	b.Write(c.head.Bytes())
	if c.dropped > 0 {
		fmt.Fprintf(&b, "\n[... %d bayt atlandı ...]\n", c.dropped)
	}
	b.Write(c.tail)
	return DecodeOutput(b.Bytes(), oemAware), c.dropped > 0
}

var (
	kernel32   = windows.NewLazySystemDLL("kernel32.dll")
	procOEMCP  = kernel32.NewProc("GetOEMCP")
	procMBtoWC = kernel32.NewProc("MultiByteToWideChar")
)

func oemToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	cp, _, _ := procOEMCP.Call()
	n, _, _ := procMBtoWC.Call(cp, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, 0)
	if n == 0 {
		return string(b)
	}
	w := make([]uint16, n)
	procMBtoWC.Call(cp, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(unsafe.Pointer(&w[0])), n)
	return string(utf16.Decode(w))
}

// DecodeOutput turns raw process output into valid UTF-8. With oemAware (cmd.exe),
// lines that are not valid UTF-8 are decoded with the console OEM code page,
// because cmd builtins ignore `chcp 65001` when writing to a pipe.
func DecodeOutput(b []byte, oemAware bool) string {
	if !oemAware || utf8.Valid(b) {
		return CleanText(string(b))
	}
	var sb strings.Builder
	for _, ln := range bytes.SplitAfter(b, []byte("\n")) {
		if utf8.Valid(ln) {
			sb.Write(ln)
		} else {
			sb.WriteString(oemToString(ln))
		}
	}
	return CleanText(sb.String())
}

func isCmd(shell string) bool { return strings.EqualFold(strings.TrimSpace(shell), "cmd") }

// CleanText strips a UTF-8 BOM and replaces invalid sequences.
func CleanText(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return s
}

func utf16le(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[2*i] = byte(v)
		b[2*i+1] = byte(v >> 8)
	}
	return b
}

func findShell(name string, fallback string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	if fallback != "" {
		if _, err := os.Stat(fallback); err == nil {
			return fallback, nil
		}
	}
	return "", fmt.Errorf("%s bulunamadı", name)
}

// Build prepares the command. The returned cleanup removes any staged script.
func Build(spec Spec) (*exec.Cmd, func(), error) {
	noop := func() {}
	shell := strings.ToLower(strings.TrimSpace(spec.Shell))
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	var cmd *exec.Cmd
	cleanup := noop
	switch shell {
	case "", "powershell", "ps":
		spec.Shell = "powershell"
		exe, err := findShell("powershell.exe", filepath.Join(sysRoot, `System32\WindowsPowerShell\v1.0\powershell.exe`))
		if err != nil {
			return nil, noop, err
		}
		cmd = psCommand(exe, spec, &cleanup)
	case "pwsh":
		exe, err := findShell("pwsh.exe", "")
		if err != nil {
			return nil, noop, errors.New("pwsh (PowerShell 7) kurulu değil; shell=powershell kullanın")
		}
		cmd = psCommand(exe, spec, &cleanup)
	case "cmd":
		exe := filepath.Join(sysRoot, `System32\cmd.exe`)
		cmd = exec.Command(exe)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CmdLine:       fmt.Sprintf(`"%s" /d /s /c "chcp 65001>nul & %s"`, exe, spec.Command),
			HideWindow:    true,
			CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
		}
	default:
		return nil, noop, fmt.Errorf("bilinmeyen shell %q (powershell | pwsh | cmd)", spec.Shell)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW

	cwd := spec.Cwd
	if cwd == "" {
		cwd = os.Getenv("USERPROFILE")
	}
	if cwd == "" {
		cwd = os.Getenv("SystemDrive") + `\`
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		cleanup()
		return nil, noop, fmt.Errorf("çalışma dizini yok: %s", cwd)
	}
	cmd.Dir = cwd
	env := append(os.Environ(), "VDSBRIDGE=1")
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	cmd.WaitDelay = 3 * time.Second
	return cmd, cleanup, nil
}

func psCommand(exe string, spec Spec, cleanup *func()) *exec.Cmd {
	// powershell -Command reports 1 for a failing native command; propagate the real code.
	script := psPrefix + spec.Command + psSuffix
	args := []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass"}
	enc := base64.StdEncoding.EncodeToString(utf16le(script))
	if len(enc) <= 7000 {
		args = append(args, "-EncodedCommand", enc)
	} else {
		// too long for a command line: stage as a UTF-8 (BOM) script file
		dir := spec.TempDir
		if dir == "" {
			dir = os.TempDir()
		}
		_ = os.MkdirAll(dir, 0o700)
		f, err := os.CreateTemp(dir, "vds-*.ps1")
		if err == nil {
			f.WriteString("\ufeff" + script)
			f.Close()
			path := f.Name()
			*cleanup = func() { os.Remove(path) }
			args = append(args, "-File", path)
		} else {
			args = append(args, "-EncodedCommand", enc)
		}
	}
	return exec.Command(exe, args...)
}

// ---- job objects ----

type jobHandle struct{ h windows.Handle }

func newJobFor(pid int) *jobHandle {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		windows.CloseHandle(h)
		return nil
	}
	defer windows.CloseHandle(ph)
	if err := windows.AssignProcessToJobObject(h, ph); err != nil {
		windows.CloseHandle(h)
		return nil
	}
	return &jobHandle{h}
}

func (j *jobHandle) kill() {
	if j != nil {
		windows.TerminateJobObject(j.h, 1)
	}
}

func (j *jobHandle) close() {
	if j != nil {
		windows.CloseHandle(j.h)
	}
}

func killTree(cmd *exec.Cmd, j *jobHandle) {
	if j != nil {
		j.kill()
		return
	}
	if cmd.Process != nil {
		_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(cmd.Process.Pid)).Run()
		_ = cmd.Process.Kill()
	}
}

// Run executes a command in the foreground and waits for it.
func Run(ctx context.Context, spec Spec) proto.ExecResult {
	start := time.Now()
	res := proto.ExecResult{ExitCode: -1}
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}
	cmd, cleanup, err := Build(spec)
	if err != nil {
		res.Stderr = err.Error()
		return res
	}
	defer cleanup()

	out, errb := newCap(spec.MaxOutput), newCap(spec.MaxOutput)
	cmd.Stdout, cmd.Stderr = out, errb
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}
	if err := cmd.Start(); err != nil {
		res.Stderr = "başlatılamadı: " + err.Error()
		return res
	}
	job := newJobFor(cmd.Process.Pid)
	defer job.close()

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err = <-done:
	case <-timer.C:
		res.TimedOut = true
		killTree(cmd, job)
		err = <-done
	case <-ctx.Done():
		killTree(cmd, job)
		err = <-done
		res.Note = "istek iptal edildi"
	}
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	var t1, t2 bool
	res.Stdout, t1 = out.String(isCmd(spec.Shell))
	res.Stderr, t2 = errb.String(isCmd(spec.Shell))
	res.Truncated = t1 || t2
	res.DurationMs = time.Since(start).Milliseconds()
	if res.TimedOut {
		res.Note = fmt.Sprintf("%s sonra zaman aşımı; süreç ağacı sonlandırıldı", timeout)
	} else if err != nil && cmd.ProcessState == nil {
		res.Stderr += "\n" + err.Error()
	}
	return res
}
