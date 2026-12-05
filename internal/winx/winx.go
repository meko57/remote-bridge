// Package winx holds small Windows helpers shared by both programs: copying a running exe over
// an installed one, and restarting the program with administrator rights.
package winx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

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
