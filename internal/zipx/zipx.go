// Package zipx holds the zip helpers shared by the agent (directory download,
// extract-on-upload) and the client (directory upload, extract-on-download).
package zipx

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Kind classifies extraction failures that are not plain OS errors.
type Kind int

const (
	KindBad    Kind = iota + 1 // not a valid zip / contains symlinks
	KindUnsafe                 // path traversal, absolute path, drive or stream name
	KindExists                 // would overwrite an existing file
)

type Error struct {
	Kind Kind
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func fail(k Kind, format string, a ...any) *Error {
	return &Error{Kind: k, Msg: fmt.Sprintf(format, a...)}
}

// As reports whether err is a *Error and returns it.
func As(err error) (*Error, bool) {
	var ze *Error
	if errors.As(err, &ze) {
		return ze, true
	}
	return nil, false
}

// packed lists file types that are compressed already: deflating them again costs time and gains nothing.
var packed = map[string]bool{
	".zip": true, ".7z": true, ".rar": true, ".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".zst": true, ".br": true, ".cab": true,
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".avif": true, ".heic": true,
	".mp3": true, ".m4a": true, ".aac": true, ".ogg": true, ".flac": true, ".mp4": true, ".mkv": true, ".webm": true, ".mov": true, ".avi": true,
	".docx": true, ".xlsx": true, ".pptx": true, ".jar": true, ".nupkg": true, ".whl": true, ".apk": true, ".msix": true, ".woff": true, ".woff2": true,
}

// WriteZip streams dir as a zip archive (entries relative to dir, '/' separated).
func WriteZip(w io.Writer, dir string) error {
	zw := zip.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		name := filepath.ToSlash(rel)
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if d.IsDir() {
			h, _ := zip.FileInfoHeader(fi)
			h.Name = name + "/"
			h.Method = zip.Store
			_, err := zw.CreateHeader(h)
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer in.Close()
		h, _ := zip.FileInfoHeader(fi)
		h.Name = name
		h.Method = zip.Deflate
		if packed[strings.ToLower(filepath.Ext(p))] {
			h.Method = zip.Store
		}
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = io.Copy(fw, in)
		return err
	})
	if err != nil {
		return err
	}
	return zw.Close()
}

// SafeJoin joins an archive member name under dest and rejects traversal.
func SafeJoin(dest, name string) (string, error) {
	n := strings.ReplaceAll(name, `\`, "/")
	if n == "" || strings.HasPrefix(n, "/") || strings.Contains(n, ":") {
		return "", fmt.Errorf("güvensiz arşiv girdisi: %q", name)
	}
	for _, seg := range strings.Split(n, "/") {
		if seg == ".." {
			return "", fmt.Errorf("güvensiz arşiv girdisi (..): %q", name)
		}
	}
	target := filepath.Join(dest, filepath.FromSlash(n))
	ld := strings.ToLower(filepath.Clean(dest))
	lt := strings.ToLower(target)
	if lt != ld && !strings.HasPrefix(lt, ld+`\`) {
		return "", fmt.Errorf("güvensiz arşiv girdisi: %q", name)
	}
	return target, nil
}

// ExtractZip unpacks zipPath into dest. Existing files are only replaced when overwrite
// is set; every member is validated before anything is written. Non-OS failures are *Error.
func ExtractZip(zipPath, dest string, overwrite bool) (int, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, fail(KindBad, "geçersiz zip: %v", err)
	}
	defer zr.Close()
	type item struct {
		f      *zip.File
		target string
	}
	var items []item
	for _, f := range zr.File {
		if f.Mode()&os.ModeSymlink != 0 {
			return 0, fail(KindBad, "sembolik bağ içeren arşiv reddedildi: %s", f.Name)
		}
		t, err := SafeJoin(dest, f.Name)
		if err != nil {
			return 0, fail(KindUnsafe, "%v", err)
		}
		if !f.FileInfo().IsDir() && !overwrite {
			if _, err := os.Stat(t); err == nil {
				return 0, fail(KindExists, "hedefte zaten var (overwrite=true gerekir): %s", t)
			}
		}
		items = append(items, item{f, t})
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return 0, err
	}
	n := 0
	for _, it := range items {
		if it.f.FileInfo().IsDir() {
			if err := os.MkdirAll(it.target, 0o755); err != nil {
				return n, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(it.target), 0o755); err != nil {
			return n, err
		}
		rc, err := it.f.Open()
		if err != nil {
			return n, err
		}
		out, err := os.OpenFile(it.target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return n, err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return n, err
		}
		_ = os.Chtimes(it.target, it.f.Modified, it.f.Modified)
		n++
	}
	return n, nil
}
