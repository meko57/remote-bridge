package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"vdsbridge/internal/client"
	"vdsbridge/internal/consolex"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/winx"
)

// The PC-side installer: copies vdsctl.exe into the user's own program folder (no administrator
// rights), puts it on the user's PATH, adds Start Menu shortcuts and an "Apps & features" entry.
// Nothing outside the user's profile (HKCU, %LOCALAPPDATA%, the user's Start Menu) is touched.

const (
	exeName      = "vdsctl.exe"
	uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\VdsBridge`
	envKey       = `Environment`
)

type installOpts struct {
	Dir       string // program folder
	UserPath  bool   // add Dir to the user's PATH
	Shortcuts bool   // Start Menu shortcuts
	Desktop   bool   // a desktop shortcut for the live-view app
	Register  bool   // "Apps & features" entry
	// overridable for tests
	RegKey     string
	MenuDir    string
	DesktopDir string
	EnvPath    func() (string, error) // current user PATH (raw)
	SetPath    func(string) error
	Out        io.Writer
	SkipCopy   bool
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
	return filepath.Join(base, "Microsoft", "Windows", "Start Menu", "Programs", "VdsBridge")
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
		o.Out = os.Stdout
	}
}

// desktopDir is the user's desktop folder (it may be redirected, e.g. to OneDrive).
func desktopDir() string {
	if d, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, 0); err == nil && d != "" {
		return d
	}
	return filepath.Join(os.Getenv("USERPROFILE"), "Desktop")
}

const (
	viewerLnk  = "VdsBridge Canlı İzleyici.lnk"
	viewerDesc = "Claude'un VDS'te ne yaptığını canlı izler (Durdur düğmesiyle). Bu uygulama açıkken Claude VDS'e erişebilir, kapatınca erişemez."
)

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

// installSelf copies this exe to the program folder and wires it into the user's environment.
func installSelf(o installOpts) (string, error) {
	o.fill()
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dst := filepath.Join(o.Dir, exeName)
	fmt.Fprintln(o.Out, "1/4 Program dosyası")
	if !o.SkipCopy {
		if err := winx.CopyExe(self, dst); err != nil {
			return "", fmt.Errorf("program kopyalanamadı: %w", err)
		}
	}
	fmt.Fprintln(o.Out, "    ", dst)

	fmt.Fprintln(o.Out, "2/4 PATH (yalnızca sizin hesabınız)")
	if !o.UserPath {
		fmt.Fprintln(o.Out, "     atlandı")
	} else if changed, err := addToUserPath(o, o.Dir); err != nil {
		fmt.Fprintln(o.Out, "     UYARI:", err)
	} else if changed {
		fmt.Fprintln(o.Out, "     eklendi: yeni açılan PowerShell/cmd pencerelerinde 'vdsctl' yazabilirsiniz")
	} else {
		fmt.Fprintln(o.Out, "     zaten ekli")
	}

	fmt.Fprintln(o.Out, "3/4 Başlat menüsü")
	if !o.Shortcuts {
		fmt.Fprintln(o.Out, "     atlandı")
	} else if err := makeShortcuts(o, dst); err != nil {
		fmt.Fprintln(o.Out, "     UYARI:", err)
	} else {
		fmt.Fprintln(o.Out, "     ", o.MenuDir)
	}
	if o.Desktop {
		_ = os.MkdirAll(o.DesktopDir, 0o755)
		if err := makeLnk(filepath.Join(o.DesktopDir, viewerLnk), dst, "view --gui", viewerDesc, 7); err != nil {
			fmt.Fprintln(o.Out, "     UYARI (masaüstü kısayolu):", err)
		} else {
			fmt.Fprintln(o.Out, "      masaüstü kısayolu eklendi:", strings.TrimSuffix(viewerLnk, ".lnk"))
		}
	}

	fmt.Fprintln(o.Out, "4/4 Uygulamalar ve özellikler")
	if !o.Register {
		fmt.Fprintln(o.Out, "     atlandı")
	} else if err := registerUninstall(o, dst); err != nil {
		fmt.Fprintln(o.Out, "     UYARI:", err)
	} else {
		fmt.Fprintln(o.Out, "      kaldırma girdisi eklendi (Ayarlar > Uygulamalar > VdsBridge)")
	}
	return dst, nil
}

func cmdInstall(args []string) error {
	fs, _ := newFS("install")
	dir := fs.String("dir", "", "kurulum klasörü (varsayılan: %LOCALAPPDATA%\\Programs\\VdsBridge)")
	noPath := fs.Bool("no-path", false, "PATH'e ekleme")
	noMenu := fs.Bool("no-shortcuts", false, "Başlat menüsü kısayolları ekleme")
	noDesk := fs.Bool("no-desktop", false, "masaüstüne kısayol ekleme")
	noReg := fs.Bool("no-register", false, "'Uygulamalar ve özellikler' girdisi ekleme")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	dst, err := installSelf(installOpts{Dir: *dir, UserPath: !*noPath, Shortcuts: !*noMenu, Desktop: !*noDesk && !*noMenu, Register: !*noReg})
	if err != nil {
		return err
	}
	fmt.Println("\nKurulum tamam:", dst)
	fmt.Println("Sonraki adım: VDS'te çıkan eşleştirme dizesiyle  vdsctl pair vdsb1....")
	fmt.Println("Claude'un VDS'e bağlanabilmesi için \"" + viewerTitle + "\" uygulaması (Başlat menüsü / masaüstü) açık olmalı;")
	fmt.Println("kapatınca erişim de kapanır. Kilidi kaldırmak isterseniz kendi konsolunuzda:  vdsctl gate off")
	return nil
}

func cmdUninstall(args []string) error {
	fs, _ := newFS("uninstall")
	dir := fs.String("dir", "", "kurulum klasörü")
	purge := fs.Bool("purge", false, "eşleşmeleri ve özel anahtarları da sil (geri alınamaz)")
	yes := fs.Bool("yes", false, "onay sorma")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if *purge && !*yes {
		return errors.New("--purge eşleşmiş VDS'leri ve özel anahtarları geri alınamaz biçimde siler; onaylamak için --yes ekleyin")
	}
	o := installOpts{Dir: *dir}
	o.fill()
	if !*yes && consolex.Interactive() {
		p := consolex.NewPrompter()
		if !p.Confirm("VdsBridge (PC) kaldırılsın mı?", false) {
			fmt.Println("Vazgeçildi.")
			return nil
		}
		if !*purge && p.Confirm("Eşleşmiş VDS kayıtları ve özel anahtarlar da silinsin mi (geri alınamaz)?", false) {
			*purge = true
		}
	}
	return uninstallSelf(o, *purge)
}

func uninstallSelf(o installOpts, purge bool) error {
	o.fill()
	if changed, err := removeFromUserPath(o, o.Dir); err != nil {
		fmt.Fprintln(o.Out, "PATH temizlenemedi:", err)
	} else if changed {
		fmt.Fprintln(o.Out, "PATH girdisi kaldırıldı")
	}
	if err := os.RemoveAll(o.MenuDir); err == nil {
		fmt.Fprintln(o.Out, "Başlat menüsü kısayolları kaldırıldı")
	}
	if err := os.Remove(filepath.Join(o.DesktopDir, viewerLnk)); err == nil {
		fmt.Fprintln(o.Out, "masaüstü kısayolu kaldırıldı")
	}
	if err := registry.DeleteKey(registry.CURRENT_USER, o.RegKey); err == nil {
		fmt.Fprintln(o.Out, "Uygulamalar ve özellikler girdisi kaldırıldı")
	}
	if purge {
		home := client.ClientHome()
		if err := os.RemoveAll(home); err != nil {
			fmt.Fprintf(o.Out, "UYARI: %s silinemedi: %v\n", home, err)
		} else {
			fmt.Fprintln(o.Out, "eşleşmeler ve özel anahtarlar silindi:", home)
			fmt.Fprintln(o.Out, "VDS tarafında da yetkiyi kaldırmak için VDS'te:  vdsagent revoke <ad>")
		}
	} else {
		fmt.Fprintln(o.Out, "eşleşmeler korundu (yeniden kurarsanız çalışmaya devam eder); silmek için: vdsctl uninstall --purge --yes")
	}
	removeProgramDir(o)
	fmt.Fprintln(o.Out, "\nClaude'a eklediyseniz ayrıca kaldırın:  claude mcp remove vdsbridge")
	return nil
}

// removeProgramDir deletes vdsctl.exe and its folder. The running exe cannot delete itself, so
// a detached helper does it a moment after this process ends. Only the files we installed are
// removed, never the folder's other contents.
func removeProgramDir(o installOpts) {
	exe := filepath.Join(o.Dir, exeName)
	for _, f := range []string{exe + ".old", exe + ".new"} {
		_ = os.Remove(f)
	}
	if err := os.Remove(exe); err == nil {
		_ = os.Remove(o.Dir)
		fmt.Fprintln(o.Out, "program klasörü silindi:", o.Dir)
		return
	}
	// still in use (we are it): delete after we exit
	script := fmt.Sprintf(`ping -n 3 127.0.0.1 >nul & del /f /q "%s" & rmdir "%s"`, exe, o.Dir)
	cmd := exec.Command("cmd.exe", "/c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS}
	if err := cmd.Start(); err == nil {
		fmt.Fprintln(o.Out, "program klasörü birkaç saniye içinde silinecek:", o.Dir)
	} else {
		fmt.Fprintln(o.Out, "program klasörünü elle silebilirsiniz:", o.Dir)
	}
}

// ---- user PATH ----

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

// pathAdd appends dir to a PATH string unless it is already there.
func pathAdd(cur, dir string) (string, bool) {
	for _, e := range strings.Split(cur, ";") {
		if samePath(e, dir) {
			return cur, false
		}
	}
	cur = strings.TrimRight(cur, ";")
	if cur == "" {
		return dir, true
	}
	return cur + ";" + dir, true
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

func addToUserPath(o installOpts, dir string) (bool, error) {
	cur, err := o.EnvPath()
	if err != nil {
		return false, err
	}
	next, changed := pathAdd(cur, dir)
	if !changed {
		return false, nil
	}
	return true, o.SetPath(next)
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

// ---- Start Menu and "Apps & features" ----

func makeShortcuts(o installOpts, exe string) error {
	if err := os.MkdirAll(o.MenuDir, 0o755); err != nil {
		return err
	}
	if err := makeLnk(filepath.Join(o.MenuDir, viewerLnk), exe, "view --gui", viewerDesc, 7); err != nil {
		return err
	}
	return makeLnk(filepath.Join(o.MenuDir, "VdsBridge Yönetim.lnk"), exe, "", "Eşleştirme, durum, Claude bağlantısı, kaldırma", 1)
}

// makeLnk creates a .lnk through the shell's own COM object. The values travel in environment
// variables, never inside the script text.
func makeLnk(lnk, target, args, desc string, style int) error {
	// WScript.Shell saves through the ANSI code page: a name such as "Canlı İzleyici" is mangled
	// (or refused) on a machine whose code page lacks those letters. So it writes to an ASCII
	// name first and Go, which is Unicode-clean, renames it to the real one.
	final := lnk
	lnk = filepath.Join(filepath.Dir(final), fmt.Sprintf("vdsbridge-%d.lnk", time.Now().UnixNano()))
	defer os.Remove(lnk)
	script := `$s=(New-Object -ComObject WScript.Shell).CreateShortcut($env:VB_LNK);` +
		`$s.TargetPath=$env:VB_TARGET;$s.Arguments=$env:VB_ARGS;$s.WorkingDirectory=$env:VB_DIR;` +
		`$s.Description=$env:VB_DESC;$s.WindowStyle=[int]$env:VB_STYLE;$s.IconLocation=$env:VB_TARGET+',0';$s.Save()`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Env = append(os.Environ(), "VB_LNK="+lnk, "VB_TARGET="+target, "VB_ARGS="+args,
		"VB_DIR="+filepath.Dir(target), "VB_DESC="+desc, fmt.Sprintf("VB_STYLE=%d", style))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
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
		"DisplayName":     "VdsBridge (PC tarafı)",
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
