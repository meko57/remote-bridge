package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/winx"
)

// The setup and settings side of the app window (viewer.Panel): State is what the page shows,
// Do is what its buttons do.

const vdsInstallCommand = "irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsagent.ps1 | iex"

type serverState struct {
	Name      string   `json:"name"`
	Hosts     []string `json:"hosts"`
	Port      int      `json:"port"`
	Added     string   `json:"added"`
	Default   bool     `json:"default"`
	Watching  bool     `json:"watching"`
	CredSaved bool     `json:"cred_saved"`
}

type recordingState struct {
	Dir     string `json:"dir"`
	Profile string `json:"profile"`
	Host    string `json:"host"`
	Started string `json:"started"`
}

type panelState struct {
	Version    string        `json:"version"`
	Home       string        `json:"home"`
	Exe        string        `json:"exe"`
	Installed  bool          `json:"installed"`   // this process is the installed copy
	HasInstall bool          `json:"has_install"` // an installed copy exists
	InstallDir string        `json:"install_dir"`
	VDSCommand string        `json:"vds_command"`
	Servers    []serverState `json:"servers"`
	Claude     struct {
		Agents  []agentSnippet `json:"agents"`
		Found   bool           `json:"found"`
		Command string         `json:"command"`
	} `json:"claude"`
	Skill struct {
		Path  string `json:"path"`
		State string `json:"state"`
	} `json:"skill"`
	Gate struct {
		On     bool `json:"on"`
		EnvOff bool `json:"env_off"`
	} `json:"gate"`
	Recordings []recordingState `json:"recordings"`
}

func (a *app) State(ctx context.Context) (any, error) {
	profiles, def, err := a.store.List()
	if err != nil {
		return nil, err
	}
	s := panelState{Version: proto.Version, Home: a.home, Installed: runningInstalled(), InstallDir: defaultInstallDir(),
		VDSCommand: vdsInstallCommand, Servers: []serverState{}, Recordings: a.recordings()}
	s.Exe, _ = os.Executable()
	if _, err := os.Stat(installedExe()); err == nil {
		s.HasInstall = true
	}
	watching := a.view.Watching()
	for _, p := range profiles {
		sv := serverState{Name: p.Name, Hosts: p.Hosts, Port: p.Port, Added: p.AddedAt,
			Default: p.Name == def, Watching: p.Name == watching}
		hosts := p.Hosts
		if p.RDPHost != "" {
			hosts = []string{p.RDPHost}
		}
		for _, h := range hosts {
			if client.SavedCredentialExists(h) {
				sv.CredSaved = true
				break
			}
		}
		s.Servers = append(s.Servers, sv)
	}
	exe := mcpExe()
	s.Claude.Agents, s.Claude.Command = agentSnippets(exe), claudeAddLine(exe)
	_, cerr := findClaude()
	s.Claude.Found = cerr == nil
	if dir, err := defaultSkillDir(); err == nil {
		s.Skill.Path, s.Skill.State = filepath.Join(dir, "SKILL.md"), skillState(dir)
	}
	s.Gate.On, s.Gate.EnvOff = client.GateEnabled(a.home), client.GateEnvOff()
	return s, nil
}

func (a *app) recordingsDir() string { return filepath.Join(a.home, "recordings") }

// recordings lists the newest recorded sessions.
func (a *app) recordings() []recordingState {
	out := []recordingState{}
	entries, _ := os.ReadDir(a.recordingsDir())
	for _, e := range entries {
		dir := filepath.Join(a.recordingsDir(), e.Name())
		b, err := os.ReadFile(filepath.Join(dir, "session.json"))
		if !e.IsDir() || err != nil {
			continue
		}
		r := recordingState{Dir: dir}
		_ = json.Unmarshal(b, &struct {
			Profile *string `json:"profile"`
			Host    *string `json:"host"`
			Started *string `json:"started"`
		}{&r.Profile, &r.Host, &r.Started})
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started > out[j].Started })
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

// panelArgs is the union of the fields the page's operations send.
type panelArgs struct {
	Name     string `json:"name"`
	Code     string `json:"code"`
	RDPHost  string `json:"rdp_host"`
	Menu     bool   `json:"menu"`
	Desktop  bool   `json:"desktop"`
	Register bool   `json:"register"`
	Force    bool   `json:"force"`
	On       bool   `json:"on"`
	Purge    bool   `json:"purge"`
	Dir      string `json:"dir"`
}

func (a *app) Do(ctx context.Context, op string, body json.RawMessage) (any, error) {
	var in panelArgs
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, errors.New("geçersiz istek")
	}
	switch op {
	case "install":
		var out bytes.Buffer
		dst, err := installSelf(installOpts{Shortcuts: in.Menu, Desktop: in.Desktop, Register: in.Register, Out: &out})
		if err != nil {
			return nil, err
		}
		return map[string]any{"exe": dst, "log": logLines(out.String())}, nil
	case "launch-installed":
		if _, err := os.Stat(installedExe()); err != nil {
			return nil, errors.New("kurulu kopya bulunamadı; önce Kur'a basın")
		}
		a.mu.Lock()
		a.relaunch = true
		a.mu.Unlock()
		a.closeAfter(400 * time.Millisecond)
	case "pair":
		return a.pair(ctx, in)
	case "test":
		return a.test(ctx, in.Name)
	case "watch":
		return nil, a.watch(in.Name)
	case "default":
		return nil, a.store.SetDefault(in.Name)
	case "remove":
		return nil, a.remove(in.Name)
	case "mstsc":
		return nil, a.remoteDesktop(in.Name)
	case "claude-add":
		exe := mcpExe()
		if inTempDir(exe) { // the one-line installer deletes its download when the window closes
			return nil, errors.New("bu dosya geçici bir klasörden çalışıyor ve silinecek; önce Kur'a basın")
		}
		out, err := claudeAdd(ctx, exe)
		if err != nil {
			return nil, err
		}
		return map[string]any{"output": out}, nil
	case "skill-install":
		dir, err := defaultSkillDir()
		if err != nil {
			return nil, err
		}
		needs, err := skillInstall(dir, in.Force)
		if err != nil {
			return nil, err
		}
		return map[string]any{"needs_confirm": needs}, nil
	case "gate":
		// Lifting the interlock needs a click in a native Windows dialog on top of the page's own
		// question, so that a request alone cannot do it.
		if !in.On && !winx.Confirm("VdsBridge: uygulama kilidi",
			"Kilit kapatılsın mı?\n\nClaude, VdsBridge penceresi kapalıyken de VDS'e erişebilir.") {
			return nil, errors.New("vazgeçildi; kilit açık kaldı")
		}
		return nil, client.SetGate(a.home, in.On)
	case "replay":
		return nil, a.replay(in.Dir)
	case "uninstall":
		var out bytes.Buffer
		uninstallSelf(installOpts{Out: &out})
		if in.Purge {
			a.mu.Lock()
			a.purge = true
			a.mu.Unlock()
			a.view.Detach()
			fmt.Fprintln(&out, "Eşleşmeler ve özel anahtarlar pencere kapanınca silinecek. VDS'te yetkiyi kaldırmak için: vdsagent revoke <ad>")
		} else {
			fmt.Fprintln(&out, "Eşleşmeler korundu: "+a.home)
		}
		a.closeAfter(8 * time.Second)
		return map[string]any{"log": logLines(out.String())}, nil
	case "quit":
		a.closeAfter(200 * time.Millisecond)
	default:
		return nil, fmt.Errorf("bilinmeyen işlem: %s", op)
	}
	return nil, nil
}

func logLines(s string) []string { return strings.Split(strings.TrimRight(s, "\r\n"), "\n") }

// inTempDir reports whether path lies below the temporary folder.
func inTempDir(path string) bool {
	rel, err := filepath.Rel(os.TempDir(), path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// closeAfter ends the app a moment later, so that the page still gets its answer.
func (a *app) closeAfter(d time.Duration) { time.AfterFunc(d, a.cancel) }

func (a *app) pair(ctx context.Context, in panelArgs) (any, error) {
	// a string copied out of a console window may carry line breaks or the old command in front
	code := strings.Join(strings.Fields(strings.TrimPrefix(strings.TrimSpace(in.Code), "vdsctl pair ")), "")
	if !strings.HasPrefix(code, "vdsb1.") {
		return nil, errors.New("eşleştirme dizesi \"vdsb1.\" ile başlamalı")
	}
	profiles, _, err := a.store.List()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	p, err := client.Pair(ctx, a.store, code, strings.TrimSpace(in.Name), strings.TrimSpace(in.RDPHost), len(profiles) == 0)
	if err != nil {
		return nil, err
	}
	if a.view.Watching() == "" {
		if err := a.watch(p.Name); err != nil {
			return nil, err
		}
	}
	return map[string]any{"name": p.Name}, nil
}

func (a *app) watch(name string) error {
	c, err := a.store.Open(name)
	if err != nil {
		return err
	}
	a.view.Attach(c, name)
	return nil
}

// test checks the connection to one VDS and says what it found, in the page's words.
func (a *app) test(ctx context.Context, name string) (any, error) {
	c, err := a.store.Open(name)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.Source = "viewer" // the app itself, not the agent
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	t0 := time.Now()
	ping, err := c.Ping(ctx)
	if err != nil {
		return nil, fmt.Errorf("bağlanılamadı: %w", err)
	}
	lines := []string{fmt.Sprintf("Bağlantı tamam: ajan %s, %d ms.", ping.Version, time.Since(t0).Milliseconds())}
	info, err := c.Info(ctx)
	if err != nil {
		return map[string]any{"lines": append(lines, "Ayrıntı okunamadı: "+err.Error())}, nil
	}
	lines = append(lines, fmt.Sprintf("%s, %s %s", info.Hostname, info.OS, info.Build))
	if h := info.Session.Helper; h.Ready {
		lines = append(lines, fmt.Sprintf("Masaüstü hazır (oturum %d, %s).", h.Session, h.User))
	} else {
		lines = append(lines, "Masaüstü şu an hazır değil: "+h.Detail)
	}
	if info.Control.Paused {
		lines = append(lines, "Claude şu an DURDURULMUŞ (canlı izlemedeki \"Devam et\" ile açılır).")
	}
	if ping.Version != proto.Version {
		lines = append(lines, fmt.Sprintf("Not: VDS'teki ajan %s, bu uygulama %s. VDS'te kurulum komutunu yeniden çalıştırıp \"güncelle\"yi seçebilirsiniz.", ping.Version, proto.Version))
	}
	return map[string]any{"lines": lines}, nil
}

func (a *app) remove(name string) error {
	watched := a.view.Watching() == name
	if err := a.store.Remove(name); err != nil {
		return err
	}
	if !watched {
		return nil
	}
	profiles, def, err := a.store.List()
	if err != nil {
		return err
	}
	if next := pickProfile(profiles, def); next != "" && a.watch(next) == nil {
		return nil
	}
	a.view.Detach()
	return nil
}

// remoteDesktop opens Windows' own Remote Desktop client on the VDS. The person signs in there and
// may tick "remember me"; the password never reaches this program.
func (a *app) remoteDesktop(name string) error {
	c, err := a.store.Open(name)
	if err != nil {
		return err
	}
	defer c.Close()
	host, port := c.RDPTarget()
	target := host
	if port != 3389 {
		target = net.JoinHostPort(host, strconv.Itoa(port))
	}
	cmd := exec.Command("mstsc.exe", "/v:"+target)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("Uzak Masaüstü açılamadı: %w", err)
	}
	return cmd.Process.Release()
}

// replay opens one of the recordings in a window of its own.
func (a *app) replay(dir string) error {
	rel, err := filepath.Rel(a.recordingsDir(), dir)
	if err != nil || rel == "." || rel == ".." || filepath.Base(rel) != rel {
		return errors.New("kayıt bulunamadı")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return startDetached(self, "replay", filepath.Join(a.recordingsDir(), rel))
}
