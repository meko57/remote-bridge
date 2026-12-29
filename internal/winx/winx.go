// Package winx holds small Windows helpers shared by both programs: copying a running exe over
// an installed one, restarting the program with administrator rights, native dialogs and
// starting child processes without a console window.
package winx

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// EnvOr returns the environment variable k, or def when it is empty.
func EnvOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// CopyExe copies src to dst atomically. A running dst cannot be overwritten but can be renamed,
// so the old file is moved to dst+".old" first. Copying a file onto itself is a no-op.
func CopyExe(src, dst string) error {
	if a, err1 := os.Stat(src); err1 == nil {
		if b, err2 := os.Stat(dst); err2 == nil && os.SameFile(a, b) {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Remove(dst + ".old")
	if _, err := os.Stat(dst); err == nil {
		if err := os.Rename(dst, dst+".old"); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("eski dosya değiştirilemedi (kullanımda): %w", err)
		}
	}
	return os.Rename(tmp, dst)
}

// ErrDeclined is returned by Elevate when the user answers "No" to the Windows consent prompt.
var ErrDeclined = fmt.Errorf("yönetici onayı verilmedi")

// Elevate starts exe with args under the "runas" verb: Windows shows its consent prompt (UAC)
// and the new process gets its own console window. It returns as soon as the process has started.
func Elevate(exe string, args []string) error {
	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	params, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return err
	}
	dir, _ := windows.UTF16PtrFromString(filepath.Dir(exe))
	if err := windows.ShellExecute(0, verb, file, params, dir, windows.SW_SHOWNORMAL); err != nil {
		if err == windows.ERROR_CANCELLED {
			return ErrDeclined
		}
		return err
	}
	return nil
}

// HideConsole detaches this process from its console window. A console program that was started
// from a shortcut then behaves like a windowed app: nothing stays on the taskbar. Output written
// afterwards goes nowhere (and fails silently).
func HideConsole() {
	_, _, _ = windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole").Call()
}

// NoWindow keeps a console child (cmdkey, powershell, a .cmd shim) from flashing its own console
// window when it is started by a program that has none.
func NoWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// Detached makes cmd a process of its own: it lives on after the one that started it.
func Detached(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
}

// Confirm asks a yes/no question in a native Windows dialog whose default button is "No".
func Confirm(title, text string) bool {
	t, err1 := windows.UTF16PtrFromString(text)
	c, err2 := windows.UTF16PtrFromString(title)
	if err1 != nil || err2 != nil {
		return false
	}
	const yesNo, warning, defaultNo, foreground, topmost, yes = 0x4, 0x30, 0x100, 0x10000, 0x40000, 6
	r, err := windows.MessageBox(0, t, c, yesNo|warning|defaultNo|foreground|topmost)
	return err == nil && r == yes
}

// MessageBox shows a small modal dialog. It is how a program without a console tells the user
// something (an error, "already running").
func MessageBox(title, text string, isError bool) {
	t, err1 := windows.UTF16PtrFromString(text)
	c, err2 := windows.UTF16PtrFromString(title)
	if err1 != nil || err2 != nil {
		return
	}
	flags := uint32(0x40) // MB_ICONINFORMATION
	if isError {
		flags = 0x10 // MB_ICONERROR
	}
	_, _ = windows.MessageBox(0, t, c, flags)
}
