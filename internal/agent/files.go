package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/proto"
	"vdsbridge/internal/zipx"
)

// FsError carries an HTTP status and a stable machine-readable code.
type FsError struct {
	Status int
	Code   string
	Msg    string
}

func (e *FsError) Error() string { return e.Msg }

func fsErr(status int, code, format string, a ...any) *FsError {
	return &FsError{Status: status, Code: code, Msg: fmt.Sprintf(format, a...)}
}

func mapOSErr(err error, path string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return fsErr(http.StatusNotFound, "not_found", "bulunamadı: %s", path)
	case errors.Is(err, fs.ErrPermission):
		return fsErr(http.StatusForbidden, "permission", "erişim reddedildi: %s", path)
	case errors.Is(err, fs.ErrExist):
		return fsErr(http.StatusConflict, "exists", "zaten var: %s", path)
	}
	return err
}

type Files struct {
	Roots []string
	Home  string
}

var envRe = regexp.MustCompile(`%([A-Za-z0-9_()]+)%`)

// Resolve expands %VARS%, normalises separators and enforces the optional root allow-list.
func (f *Files) Resolve(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", fsErr(http.StatusBadRequest, "bad_path", "yol boş")
	}
	p = envRe.ReplaceAllStringFunc(p, func(m string) string {
		if v := os.Getenv(strings.Trim(m, "%")); v != "" {
			return v
		}
		return m
	})
	p = strings.ReplaceAll(p, "/", `\`)
	if strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `\\?\`) {
		return "", fsErr(http.StatusBadRequest, "bad_path", "aygıt yolları (\\\\.\\ ve \\\\?\\) desteklenmez")
	}
	if !filepath.IsAbs(p) {
		return "", fsErr(http.StatusBadRequest, "bad_path", "mutlak yol gerekli (örn. C:\\klasor): %s", p)
	}
	p = filepath.Clean(p)
	if len(f.Roots) > 0 && !f.underRoots(p) {
		return "", fsErr(http.StatusForbidden, "outside_roots", "yol izin verilen köklerin dışında: %s", p)
	}
	return p, nil
}

func (f *Files) underRoots(p string) bool {
	lp := strings.ToLower(p)
	for _, r := range f.Roots {
		lr := strings.ToLower(filepath.Clean(r))
		if lp == lr || strings.HasPrefix(lp, strings.TrimRight(lr, `\`)+`\`) {
			return true
		}
	}
	return false
}

func isoTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func attrString(fi fs.FileInfo) string {
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return ""
	}
	var s []string
	if d.FileAttributes&syscall.FILE_ATTRIBUTE_HIDDEN != 0 {
		s = append(s, "hidden")
	}
	if d.FileAttributes&syscall.FILE_ATTRIBUTE_SYSTEM != 0 {
		s = append(s, "system")
	}
	if d.FileAttributes&syscall.FILE_ATTRIBUTE_READONLY != 0 {
		s = append(s, "readonly")
	}
	return strings.Join(s, ",")
}

func entryType(fi fs.FileInfo) string {
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return "link"
	case fi.IsDir():
		return "dir"
	}
	return "file"
}

const maxListEntries = 5000

func (f *Files) List(p string) (proto.FileList, error) {
	trim := strings.TrimSpace(p)
	if trim == "" || trim == `\` || trim == "/" {
		out := proto.FileList{Path: ""}
		mask, _ := windows.GetLogicalDrives()
		for i := 0; i < 26; i++ {
			if mask&(1<<uint(i)) != 0 {
				out.Entries = append(out.Entries, proto.FileEntry{Name: fmt.Sprintf("%c:\\", 'A'+i), Type: "drive"})
			}
		}
		return out, nil
	}
	path, err := f.Resolve(p)
	if err != nil {
		return proto.FileList{}, err
	}
	ents, err := os.ReadDir(path)
	if err != nil {
		return proto.FileList{}, mapOSErr(err, path)
	}
	out := proto.FileList{Path: path}
	for _, e := range ents {
		if len(out.Entries) >= maxListEntries {
			out.Truncated = true
			break
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		fe := proto.FileEntry{Name: e.Name(), Type: entryType(fi), Attrs: attrString(fi), ModTime: isoTime(fi.ModTime())}
		if !fi.IsDir() {
			fe.Size = fi.Size()
		}
		out.Entries = append(out.Entries, fe)
	}
	sort.SliceStable(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if (a.Type == "dir") != (b.Type == "dir") {
			return a.Type == "dir"
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return out, nil
}

func (f *Files) Stat(p string) (proto.FileStat, error) {
	path, err := f.Resolve(p)
	if err != nil {
		return proto.FileStat{}, err
	}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return proto.FileStat{Path: path}, nil
	}
	if err != nil {
		return proto.FileStat{}, mapOSErr(err, path)
	}
	return proto.FileStat{Path: path, Exists: true, Type: entryType(fi), Size: fi.Size(), ModTime: isoTime(fi.ModTime())}, nil
}

func sha256File(path string) (string, int64, error) {
	fh, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer fh.Close()
	h := sha256.New()
	n, err := io.Copy(h, fh)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// protected reports paths that must never be deleted or moved through the API.
func (f *Files) protected(p string) bool {
	lp := strings.ToLower(filepath.Clean(p))
	if vol := filepath.VolumeName(lp); lp == vol || lp == vol+`\` {
		return true
	}
	bad := []string{os.Getenv("SystemRoot"), filepath.Join(os.Getenv("SystemRoot"), "System32"),
		os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramData"),
		filepath.Join(os.Getenv("SystemDrive")+`\`, "Users"), f.Home}
	for _, b := range bad {
		if b != "" && lp == strings.ToLower(filepath.Clean(b)) {
			return true
		}
	}
	// anything that would delete the agent home
	if f.Home != "" {
		h := strings.ToLower(filepath.Clean(f.Home)) + `\`
		if strings.HasPrefix(lp+`\`, h) {
			return true
		}
	}
	return false
}

func (f *Files) Op(req proto.FsOpRequest) (proto.FsOpResult, error) {
	src, err := f.Resolve(req.Path)
	if err != nil {
		return proto.FsOpResult{}, err
	}
	switch req.Op {
	case "mkdir":
		if err := os.MkdirAll(src, 0o755); err != nil {
			return proto.FsOpResult{}, mapOSErr(err, src)
		}
		return proto.FsOpResult{OK: true, Path: src}, nil
	case "hash":
		sum, n, err := sha256File(src)
		if err != nil {
			return proto.FsOpResult{}, mapOSErr(err, src)
		}
		return proto.FsOpResult{OK: true, Path: src, SHA256: sum, Size: n}, nil
	case "delete":
		if f.protected(src) {
			return proto.FsOpResult{}, fsErr(http.StatusForbidden, "protected", "korumalı yol silinemez: %s", src)
		}
		fi, err := os.Lstat(src)
		if err != nil {
			return proto.FsOpResult{}, mapOSErr(err, src)
		}
		if fi.IsDir() && !req.Recursive {
			if err := os.Remove(src); err != nil {
				return proto.FsOpResult{}, fsErr(http.StatusConflict, "not_empty", "klasör boş değil (recursive=true gerekir): %s", src)
			}
		} else if err := os.RemoveAll(src); err != nil {
			return proto.FsOpResult{}, mapOSErr(err, src)
		}
		return proto.FsOpResult{OK: true, Path: src}, nil
	case "move", "copy":
		if req.Dest == "" {
			return proto.FsOpResult{}, fsErr(http.StatusBadRequest, "bad_request", "dest gerekli")
		}
		dst, err := f.Resolve(req.Dest)
		if err != nil {
			return proto.FsOpResult{}, err
		}
		if _, err := os.Stat(dst); err == nil && !req.Overwrite {
			return proto.FsOpResult{}, fsErr(http.StatusConflict, "exists", "hedef zaten var (overwrite=true gerekir): %s", dst)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return proto.FsOpResult{}, mapOSErr(err, dst)
		}
		if req.Op == "move" {
			if f.protected(src) {
				return proto.FsOpResult{}, fsErr(http.StatusForbidden, "protected", "korumalı yol taşınamaz: %s", src)
			}
			if req.Overwrite {
				os.RemoveAll(dst)
			}
			if err := os.Rename(src, dst); err == nil {
				return proto.FsOpResult{OK: true, Path: dst}, nil
			}
			n, err := copyTree(src, dst)
			if err != nil {
				return proto.FsOpResult{}, mapOSErr(err, src)
			}
			if err := os.RemoveAll(src); err != nil {
				return proto.FsOpResult{}, mapOSErr(err, src)
			}
			return proto.FsOpResult{OK: true, Path: dst, Count: n}, nil
		}
		n, err := copyTree(src, dst)
		if err != nil {
			return proto.FsOpResult{}, mapOSErr(err, src)
		}
		return proto.FsOpResult{OK: true, Path: dst, Count: n}, nil
	}
	return proto.FsOpResult{}, fsErr(http.StatusBadRequest, "bad_request", "bilinmeyen işlem: %s", req.Op)
}

func copyTree(src, dst string) (int, error) {
	count := 0
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		count++
		return out.Close()
	})
	return count, err
}

// extractZip unpacks an uploaded archive, mapping archive problems to API errors.
func extractZip(zipPath, dest string, overwrite bool) (int, error) {
	n, err := zipx.ExtractZip(zipPath, dest, overwrite)
	if err == nil {
		return n, nil
	}
	if ze, ok := zipx.As(err); ok {
		switch ze.Kind {
		case zipx.KindExists:
			return n, fsErr(http.StatusConflict, "exists", "%s", ze.Msg)
		case zipx.KindUnsafe:
			return n, fsErr(http.StatusUnprocessableEntity, "unsafe_zip", "%s", ze.Msg)
		default:
			return n, fsErr(http.StatusUnprocessableEntity, "bad_zip", "%s", ze.Msg)
		}
	}
	return n, mapOSErr(err, dest)
}
