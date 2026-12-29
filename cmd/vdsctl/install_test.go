package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"

	"vdsbridge/skill"
)

func TestPathRemove(t *testing.T) {
	dir := `C:\Users\x\AppData\Local\Programs\VdsBridge`
	rest, changed := pathRemove(`C:\a;C:\b;`+strings.ToLower(dir)+`\`, dir)
	if !changed || rest != `C:\a;C:\b` {
		t.Fatalf("remove (other case, trailing slash): %q %v", rest, changed)
	}
	if rest, changed := pathRemove(`C:\a;%USERPROFILE%\bin`, dir); changed || rest != `C:\a;%USERPROFILE%\bin` {
		t.Fatalf("unrelated entries (even with %%VAR%%) stay untouched: %q", rest)
	}
}

// scratch gives install options that touch nothing outside a temp folder and a scratch registry
// key. path stands in for the user's PATH.
func scratch(t *testing.T, path *string) (installOpts, *bytes.Buffer) {
	root := t.TempDir()
	key := fmt.Sprintf(`Software\VdsBridgeTest-%d`, time.Now().UnixNano())
	t.Cleanup(func() { registry.DeleteKey(registry.CURRENT_USER, key) })
	out := &bytes.Buffer{}
	return installOpts{
		Dir: filepath.Join(root, "prog"), RegKey: key, MenuDir: filepath.Join(root, "menu"),
		DesktopDir: filepath.Join(root, "desktop"), Out: out,
		EnvPath: func() (string, error) { return *path, nil },
		SetPath: func(v string) error { *path = v; return nil },
	}, out
}

// The installer must create exactly what it promises, be repeatable, and the uninstaller must take
// it all away again without touching anything else.
func TestInstallAndUninstall(t *testing.T) {
	path := ""
	o, out := scratch(t, &path)
	o.Register = true
	path = `C:\keep\me;` + o.Dir // the entry version 0.2 added

	dst, err := installSelf(o)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("exe not copied: %v", err)
	}
	if path != `C:\keep\me` {
		t.Fatalf("the old PATH entry must go and nothing else: %q", path)
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, o.RegKey, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("uninstall entry missing: %v", err)
	}
	if v, _, _ := k.GetStringValue("UninstallString"); !strings.Contains(v, "uninstall") || !strings.Contains(v, dst) {
		t.Errorf("UninstallString %q", v)
	}
	k.Close()
	if _, err := installSelf(o); err != nil {
		t.Fatalf("reinstall: %v", err)
	}

	uninstallSelf(o)
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("program still there")
	}
	if _, err := registry.OpenKey(registry.CURRENT_USER, o.RegKey, registry.QUERY_VALUE); err == nil {
		t.Fatal("uninstall entry still there")
	}
}

// One "VdsBridge" shortcut in the Start menu and on the desktop; the shortcuts of version 0.2 are
// replaced; other people's files in those folders stay.
func TestInstallShortcuts(t *testing.T) {
	path := ""
	o, out := scratch(t, &path)
	o.Shortcuts, o.Desktop = true, true

	old := filepath.Join(o.MenuDir, legacyMenuFolder, legacyLnks[0])
	oldDesk := filepath.Join(o.DesktopDir, legacyLnks[0])
	other := filepath.Join(o.MenuDir, "Baska Program.lnk")
	for _, f := range []string{old, oldDesk, other} {
		os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := installSelf(o); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	for _, d := range []string{o.MenuDir, o.DesktopDir} {
		fi, err := os.Stat(filepath.Join(d, appLnk))
		if err != nil || fi.Size() == 0 {
			t.Fatalf("shortcut missing in %s: %v\n%s", d, err, out.String())
		}
	}
	for _, f := range []string{old, oldDesk, filepath.Dir(old)} {
		if _, err := os.Stat(f); err == nil {
			t.Fatalf("left over from version 0.2: %s", f)
		}
	}

	uninstallSelf(o)
	for _, d := range []string{o.MenuDir, o.DesktopDir} {
		if _, err := os.Stat(filepath.Join(d, appLnk)); err == nil {
			t.Fatalf("shortcut survived the uninstall in %s", d)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("another program's shortcut was removed: %v", err)
	}
}

func TestSkillInstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skills", skill.Name)
	file := filepath.Join(dir, "SKILL.md")
	if got := skillState(dir); got != "missing" {
		t.Fatalf("state %q", got)
	}
	if needs, err := skillInstall(dir, false); needs || err != nil {
		t.Fatal(needs, err)
	}
	if b, err := os.ReadFile(file); err != nil || !bytes.Equal(b, skill.SkillMD) {
		t.Fatalf("content mismatch: %v", err)
	}
	if needs, err := skillInstall(dir, false); needs || err != nil || skillState(dir) != "current" {
		t.Fatal("an identical file is fine", needs, err)
	}
	// the user's own edit is never overwritten silently
	os.WriteFile(file, []byte("my own notes"), 0o644)
	if needs, err := skillInstall(dir, false); !needs || err != nil || skillState(dir) != "different" {
		t.Fatal("a different SKILL.md needs a confirmation", needs, err)
	}
	if b, _ := os.ReadFile(file); string(b) != "my own notes" {
		t.Fatal("file changed without a confirmation")
	}
	if needs, err := skillInstall(dir, true); needs || err != nil || skillState(dir) != "current" {
		t.Fatal("confirmed overwrite", needs, err)
	}
}
