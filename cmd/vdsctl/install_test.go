package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"

	"vdsbridge/internal/consolex"
	"vdsbridge/skill"
)

func TestPathAddRemove(t *testing.T) {
	dir := `C:\Users\x\AppData\Local\Programs\VdsBridge`
	got, changed := pathAdd(`C:\a;C:\b`, dir)
	if !changed || got != `C:\a;C:\b;`+dir {
		t.Fatalf("add: %q %v", got, changed)
	}
	if again, changed := pathAdd(got, strings.ToLower(dir)+`\`); changed || again != got {
		t.Fatalf("adding an existing entry (other case, trailing slash) must be a no-op: %q", again)
	}
	if s, changed := pathAdd("", dir); !changed || s != dir {
		t.Fatalf("add to empty: %q", s)
	}
	if s, changed := pathAdd(`C:\a;`, dir); !changed || s != `C:\a;`+dir {
		t.Fatalf("trailing semicolon: %q", s)
	}
	rest, changed := pathRemove(got, dir)
	if !changed || rest != `C:\a;C:\b` {
		t.Fatalf("remove: %q %v", rest, changed)
	}
	if rest, changed := pathRemove(`C:\a;%USERPROFILE%\bin`, dir); changed || rest != `C:\a;%USERPROFILE%\bin` {
		t.Fatalf("unrelated entries (even with %%VAR%%) stay untouched: %q", rest)
	}
}

// The installer against a scratch folder and a scratch registry key: it must create exactly what
// it promises, be idempotent, and the uninstaller must take it all away again without touching
// anything else.
func TestInstallAndUninstall(t *testing.T) {
	root := t.TempDir()
	key := fmt.Sprintf(`Software\VdsBridgeTest-%d`, time.Now().UnixNano())
	defer registry.DeleteKey(registry.CURRENT_USER, key)

	path := `C:\keep\me`
	var out bytes.Buffer
	o := installOpts{
		Dir: filepath.Join(root, "prog"), UserPath: true, Shortcuts: false, Register: true,
		RegKey: key, MenuDir: filepath.Join(root, "menu"), DesktopDir: filepath.Join(root, "desktop"), Out: &out,
		EnvPath: func() (string, error) { return path, nil },
		SetPath: func(v string) error { path = v; return nil },
	}
	dst, err := installSelf(o)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("exe not copied: %v", err)
	}
	if !strings.Contains(path, o.Dir) || !strings.HasPrefix(path, `C:\keep\me;`) {
		t.Fatalf("PATH: %q", path)
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("uninstall entry missing: %v", err)
	}
	if v, _, _ := k.GetStringValue("UninstallString"); !strings.Contains(v, "uninstall") || !strings.Contains(v, dst) {
		t.Errorf("UninstallString %q", v)
	}
	k.Close()

	// second run: nothing changes, PATH is not duplicated
	before := path
	if _, err := installSelf(o); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if path != before {
		t.Fatalf("PATH changed on reinstall: %q", path)
	}

	if err := uninstallSelf(o, false); err != nil {
		t.Fatal(err)
	}
	if path != `C:\keep\me` {
		t.Fatalf("PATH after uninstall: %q", path)
	}
	if _, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE); err == nil {
		t.Fatal("uninstall entry still there")
	}
}

// The two shortcuts of the live-view app (Start menu and desktop) are real .lnk files that start
// "view --gui", and the uninstaller removes them again. Everything stays in a scratch folder.
func TestInstallShortcuts(t *testing.T) {
	root := t.TempDir()
	key := fmt.Sprintf(`Software\VdsBridgeTest-%d`, time.Now().UnixNano())
	defer registry.DeleteKey(registry.CURRENT_USER, key)
	path := `C:\keep\me`
	var out bytes.Buffer
	o := installOpts{
		Dir: filepath.Join(root, "prog"), Shortcuts: true, Desktop: true, Register: false,
		RegKey: key, MenuDir: filepath.Join(root, "menu"), DesktopDir: filepath.Join(root, "desktop"), Out: &out,
		EnvPath: func() (string, error) { return path, nil },
		SetPath: func(v string) error { path = v; return nil },
	}
	if _, err := installSelf(o); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	for _, d := range []string{o.MenuDir, o.DesktopDir} {
		fi, err := os.Stat(filepath.Join(d, viewerLnk))
		if err != nil || fi.Size() == 0 {
			t.Fatalf("shortcut missing in %s: %v\n%s", d, err, out.String())
		}
	}
	if err := uninstallSelf(o, false); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{o.MenuDir, o.DesktopDir} {
		if _, err := os.Stat(filepath.Join(d, viewerLnk)); err == nil {
			t.Fatalf("shortcut survived the uninstall in %s", d)
		}
	}
}

func TestSkillInstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skills", skill.Name)
	if err := skillInstall(dir, false, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil || !bytes.Equal(b, skill.SkillMD) {
		t.Fatalf("content mismatch: %v", err)
	}
	if err := skillInstall(dir, false, nil); err != nil { // identical: fine
		t.Fatal(err)
	}
	// the user's own edit is never overwritten silently
	edited := filepath.Join(dir, "SKILL.md")
	os.WriteFile(edited, []byte("my own notes"), 0o644)
	if err := skillInstall(dir, false, nil); err == nil {
		t.Fatal("a different SKILL.md was overwritten without --force")
	}
	if b, _ := os.ReadFile(edited); string(b) != "my own notes" {
		t.Fatal("file changed despite the refusal")
	}
	if err := skillInstall(dir, true, nil); err != nil {
		t.Fatal(err)
	}
	// answering "no" in the wizard keeps the edit too
	os.WriteFile(edited, []byte("my own notes"), 0o644)
	p := &consolex.Prompter{In: bufioReader("h\n"), Out: &bytes.Buffer{}}
	if err := skillInstall(dir, false, p); err == nil {
		t.Fatal("declined overwrite must not succeed silently")
	}
}

func TestPrompter(t *testing.T) {
	var out bytes.Buffer
	p := &consolex.Prompter{In: bufioReader("\nmerhaba\nx\nevet\nh\n"), Out: &out}
	if got := p.Ask("soru", "varsayilan"); got != "varsayilan" {
		t.Fatalf("empty answer must give the default, got %q", got)
	}
	if got := p.Ask("soru", ""); got != "merhaba" {
		t.Fatalf("got %q", got)
	}
	if !p.Confirm("emin misiniz?", false) { // "x" is retried, "evet" is yes
		t.Fatal("evet must be yes")
	}
	if p.Confirm("emin misiniz?", true) {
		t.Fatal("h must be no")
	}
	// the input ended: defaults apply, nothing loops forever
	if !p.Confirm("son", true) || p.Ask("son", "d") != "d" {
		t.Fatal("EOF must give the defaults")
	}
}

func bufioReader(s string) *bufio.Reader { return bufio.NewReader(strings.NewReader(s)) }
