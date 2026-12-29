package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/winx"
)

// The PC-side installer: copies vdsctl.exe into the user's own program folder (no administrator
// rights), adds a "VdsBridge" shortcut to the Start menu and the desktop and an entry in Windows'
// "Installed apps". Nothing outside the user's profile (HKCU, %LOCALAPPDATA%, the user's Start
// menu and desktop) is touched.

const (
	exeName      = "vdsctl.exe"
	uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\VdsBridge`
	envKey       = `Environment`
	appLnk       = "VdsBridge.lnk"
	appDesc      = "VdsBridge: VDS eslestirme ve canli izleme. Bu uygulama acikken Claude VDS'e erisebilir."
)

// What version 0.2 created; removed when found. (It also had a Start menu folder of this name.)
var legacyLnks = []string{"VdsBridge Canlı İzleyici.lnk", "VdsBridge Yönetim.lnk"}

const legacyMenuFolder = "VdsBridge"

type installOpts struct {
	Dir       string // program folder
	Shortcuts bool   // Start menu shortcut
	Desktop   bool   // desktop shortcut
	Register  bool   // "Installed apps" entry
	// overridable for tests
	RegKey     string
	MenuDir    string // the Start menu's Programs folder
	DesktopDir string
	EnvPath    func() (string, error) // current user PATH (raw)
	SetPath    func(string) error
	Out        io.Writer
}

func defaultInstallDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
	}
	return filepath.Join(base, "Programs", "VdsBridge")
}

func startMenuDir() string {
	base := os.Getenv("APPDATA")
	if base == "" {
		base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Roaming")
	}
	return filepath.Join(base, "Microsoft", "Windows", "Start Menu", "Programs")
}

func (o *installOpts) fill() {
	if o.Dir == "" {
		o.Dir = defaultInstallDir()
	}
	if o.RegKey == "" {
		o.RegKey = uninstallKey
	}
	if o.MenuDir == "" {
		o.MenuDir = startMenuDir()
	}
	if o.DesktopDir == "" {
		o.DesktopDir = desktopDir()
	}
	if o.EnvPath == nil {
		o.EnvPath = userPathGet
	}
	if o.SetPath == nil {
		o.SetPath = userPathSet
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
}

// desktopDir is the user's desktop folder (it may be redirected, e.g. to OneDrive).
func desktopDir() string {
	if d, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, 0); err == nil && d != "" {
		return d
	}
	return filepath.Join(os.Getenv("USERPROFILE"), "Desktop")
}

// installedExe is where the installed copy lives.
func installedExe() string { return filepath.Join(defaultInstallDir(), exeName) }

// runningInstalled reports whether this process is the installed copy.
func runningInstalled() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	a, err1 := os.Stat(self)
	b, err2 := os.Stat(installedExe())
	return err1 == nil && err2 == nil && os.SameFile(a, b)
}

// installSelf copies this exe to the program folder and adds what was asked for. Only a failed
// copy is an error; everything else is reported to o.Out and skipped.
func installSelf(o installOpts) (string, error) {
	o.fill()
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dst := filepath.Join(o.Dir, exeName)
	if err := winx.CopyExe(self, dst); err != nil {
		return "", fmt.Errorf("program kopyalanamadı: %w", err)
	}
	fmt.Fprintln(o.Out, "✓ Program kopyalandı:", dst)

	// version 0.2 put a command line on the user's PATH; this version has none
	if changed, err := removeFromUserPath(o, o.Dir); err == nil && changed {
		fmt.Fprintln(o.Out, "✓ Eski PATH girdisi kaldırıldı")
	}
	if o.Shortcuts || o.Desktop {
		removeLegacyShortcuts(o)
	}
	shortcut := func(dir, where string) {
		err := os.MkdirAll(dir, 0o755)
		if err == nil {
			err = makeLnk(filepath.Join(dir, appLnk), dst, appDesc)
		}
		if err != nil {
			fmt.Fprintf(o.Out, "! %s kısayolu eklenemedi: %v\n", where, err)
			return
		}
		fmt.Fprintf(o.Out, "✓ %s kısayolu eklendi: VdsBridge\n", where)
	}
	if o.Shortcuts {
		shortcut(o.MenuDir, "Başlat menüsü")
	}
	if o.Desktop {
		shortcut(o.DesktopDir, "Masaüstü")
	}
	if o.Register {
		if err := registerUninstall(o, dst); err != nil {
			fmt.Fprintln(o.Out, "! Kaldırma girdisi eklenemedi:", err)
		} else {
			fmt.Fprintln(o.Out, "✓ Ayarlar › Uygulamalar listesine eklendi")
		}
	}
	return dst, nil
}

func removeLegacyShortcuts(o installOpts) {
	folder := filepath.Join(o.MenuDir, legacyMenuFolder)
	for _, n := range legacyLnks {
		_ = os.Remove(filepath.Join(folder, n))
		_ = os.Remove(filepath.Join(o.DesktopDir, n))
	}
	_ = os.Remove(folder) // only succeeds when nothing else is in it
}

// uninstallSelf removes the program, its shortcuts and its "Installed apps" entry. Pairings and
// keys (the client home) are the caller's decision.
func uninstallSelf(o installOpts) {
	o.fill()
	if changed, err := removeFromUserPath(o, o.Dir); err != nil {
		fmt.Fprintln(o.Out, "! PATH temizlenemedi:", err)
	} else if changed {
		fmt.Fprintln(o.Out, "✓ PATH girdisi kaldırıldı")
	}
	removeLegacyShortcuts(o)
	for _, dir := range []string{o.MenuDir, o.DesktopDir} {
		if err := os.Remove(filepath.Join(dir, appLnk)); err == nil {
			fmt.Fprintln(o.Out, "✓ Kısayol kaldırıldı:", filepath.Join(dir, appLnk))
		}
	}
	if err := registry.DeleteKey(registry.CURRENT_USER, o.RegKey); err == nil {
		fmt.Fprintln(o.Out, "✓ Uygulama listesindeki girdi kaldırıldı")
	}
	removeProgramDir(o)
	fmt.Fprintln(o.Out, "Claude'a eklediyseniz oradan da kaldırın: claude mcp remove vdsbridge")
}

// removeProgramDir deletes vdsctl.exe and its folder. A running exe cannot delete itself, so a
// hidden helper does it once this process has ended. Only the files we installed are removed,
// never the folder's other contents.
func removeProgramDir(o installOpts) {
	exe := filepath.Join(o.Dir, exeName)
	for _, f := range []string{exe + ".old", exe + ".new"} {
		_ = os.Remove(f)
	}
	if err := os.Remove(exe); err == nil || os.IsNotExist(err) {
		_ = os.Remove(o.Dir)
		fmt.Fprintln(o.Out, "✓ Program klasörü silindi:", o.Dir)
		return
	}
	// the paths travel in environment variables, never inside the script text
	const script = `$ErrorActionPreference='SilentlyContinue';` +
		`Wait-Process -Id ([int]$env:VB_PID) -Timeout 600;` +
		`for($i=0;$i -lt 40;$i++){Remove-Item -LiteralPath $env:VB_EXE -Force;if(-not(Test-Path -LiteralPath $env:VB_EXE)){break};Start-Sleep -Milliseconds 500};` +
		`if(-not(Get-ChildItem -LiteralPath $env:VB_DIR -Force)){Remove-Item -LiteralPath $env:VB_DIR -Force}`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Env = append(os.Environ(), "VB_PID="+strconv.Itoa(os.Getpid()), "VB_EXE="+exe, "VB_DIR="+o.Dir)
	cmd.Dir = os.TempDir()
	winx.NoWindow(cmd)
	if err := cmd.Start(); err == nil {
		fmt.Fprintln(o.Out, "✓ Program dosyası, uygulama kapanınca silinecek (Claude açıksa onu da kapatın):", o.Dir)
	} else {
		fmt.Fprintln(o.Out, "! Program klasörünü elle silebilirsiniz:", o.Dir)
	}
}

// uninstallDialog is what Windows' "Installed apps" starts: native questions, no console.
func uninstallDialog() {
	home := client.ClientHome()
	if client.ViewerOpen(home) {
		winx.MessageBox(appTitle, "Önce VdsBridge penceresini kapatın, sonra yeniden deneyin.", false)
		return
	}
	if !winx.Confirm(appTitle, "VdsBridge bu bilgisayardan kaldırılsın mı?") {
		return
	}
	var out bytes.Buffer
	if winx.Confirm(appTitle, "Eşleşmiş VDS kayıtları ve özel anahtarlar da silinsin mi?\n\n"+
		"Bu geri alınamaz. \"Hayır\" derseniz, yeniden kurduğunuzda eşleşmeler çalışmaya devam eder.") {
		if err := os.RemoveAll(home); err != nil {
			fmt.Fprintln(&out, "! Eşleşme klasörü silinemedi:", err)
		} else {
			fmt.Fprintln(&out, "✓ Eşleşmeler ve özel anahtarlar silindi (VDS'te ayrıca: vdsagent revoke <ad>)")
		}
	}
	uninstallSelf(installOpts{Out: &out})
	winx.MessageBox(appTitle, "VdsBridge kaldırıldı.\n\n"+out.String(), false)
}

// ---- user PATH (only to clean up the entry of version 0.2) ----

func userPathGet() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, envKey, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	v, _, err := k.GetStringValue("Path")
	if err == registry.ErrNotExist {
		return "", nil
	}
	return v, err
}

func userPathSet(v string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, envKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	// keep %VAR% references expandable, as the Windows UI does
	if err := k.SetExpandStringValue("Path", v); err != nil {
		return err
	}
	broadcastEnvChange()
	return nil
}

func broadcastEnvChange() {
	env, _ := windows.UTF16PtrFromString("Environment")
	var res uintptr
	// HWND_BROADCAST, WM_SETTINGCHANGE, SMTO_ABORTIFHUNG: tells Explorer to re-read the environment
	windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(
		0xFFFF, 0x1A, 0, uintptr(unsafe.Pointer(env)), 0x2, 5000, uintptr(unsafe.Pointer(&res)))
}

func samePath(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(strings.TrimSpace(a), `\/`), strings.TrimRight(strings.TrimSpace(b), `\/`))
}

// pathRemove deletes every entry equal to dir.
func pathRemove(cur, dir string) (string, bool) {
	var keep []string
	changed := false
	for _, e := range strings.Split(cur, ";") {
		if e != "" && samePath(e, dir) {
			changed = true
			continue
		}
		keep = append(keep, e)
	}
	return strings.Join(keep, ";"), changed
}

func removeFromUserPath(o installOpts, dir string) (bool, error) {
	cur, err := o.EnvPath()
	if err != nil {
		return false, err
	}
	next, changed := pathRemove(cur, dir)
	if !changed {
		return false, nil
	}
	return true, o.SetPath(next)
}

// ---- shortcuts and "Installed apps" ----

// makeLnk creates a .lnk through the shell's own COM object. The values travel in environment
// variables, never inside the script text.
func makeLnk(lnk, target, desc string) error {
	// WScript.Shell saves through the ANSI code page, which can mangle a file name. So it writes
	// to a plain temporary name first and Go, which is Unicode-clean, renames it.
	final := lnk
	lnk = filepath.Join(filepath.Dir(final), fmt.Sprintf("vdsbridge-%d.lnk", time.Now().UnixNano()))
	defer os.Remove(lnk)
	script := `$s=(New-Object -ComObject WScript.Shell).CreateShortcut($env:VB_LNK);` +
		`$s.TargetPath=$env:VB_TARGET;$s.Arguments='';$s.WorkingDirectory=$env:VB_DIR;` +
		`$s.Description=$env:VB_DESC;$s.IconLocation=$env:VB_TARGET+',0';$s.Save()`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Env = append(os.Environ(), "VB_LNK="+lnk, "VB_TARGET="+target, "VB_DIR="+filepath.Dir(target), "VB_DESC="+desc)
	winx.NoWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("kısayol oluşturulamadı: %v: %s", err, strings.TrimSpace(string(out)))
	}
	_ = os.Remove(final) // an older shortcut of the same name is replaced
	if err := os.Rename(lnk, final); err != nil {
		return fmt.Errorf("kısayol adlandırılamadı: %w", err)
	}
	return nil
}

func registerUninstall(o installOpts, exe string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, o.RegKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	size := uint32(0)
	if st, err := os.Stat(exe); err == nil {
		size = uint32(st.Size() / 1024)
	}
	for name, val := range map[string]string{
		"DisplayName":     "VdsBridge",
		"DisplayVersion":  proto.Version,
		"Publisher":       "VdsBridge",
		"InstallLocation": filepath.Dir(exe),
		"DisplayIcon":     exe,
		"UninstallString": fmt.Sprintf(`"%s" uninstall`, exe),
	} {
		if err := k.SetStringValue(name, val); err != nil {
			return err
		}
	}
	for name, val := range map[string]uint32{"NoModify": 1, "NoRepair": 1, "EstimatedSize": size} {
		if err := k.SetDWordValue(name, val); err != nil {
			return err
		}
	}
	return nil
}
