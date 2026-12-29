// Package proto holds the wire types shared by vdsagent, vdsctl and the MCP server.
package proto

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Version is stamped by the release build (-ldflags "-X vdsbridge/internal/proto.Version=…").
var Version = "0.3.1"

const (
	DefaultPort = 47443
	PairPrefix  = "vdsb1."
	ServiceName = "VdsBridge"
)

// PairBundle is what `vdsagent pair` prints and the PC app consumes.
// It carries the CA certificate (so the client can authenticate the VDS) and a
// single-use, short-lived token (so the VDS can authenticate the pairing request).
type PairBundle struct {
	V     int      `json:"v"`
	Name  string   `json:"n"`
	Hosts []string `json:"h"`
	Port  int      `json:"p"`
	CA    string   `json:"ca"`
	Token string   `json:"t"`
	FP    string   `json:"fp"`
}

func EncodePair(b PairBundle) (string, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	zw, _ := flate.NewWriter(&buf, flate.BestCompression)
	zw.Write(raw)
	zw.Close()
	return PairPrefix + base64.RawURLEncoding.EncodeToString(buf.Bytes()), nil
}

func DecodePair(s string) (PairBundle, error) {
	var b PairBundle
	s = strings.TrimSpace(s)
	s = strings.Join(strings.Fields(s), "") // tolerate line wraps from copy/paste
	if !strings.HasPrefix(s, PairPrefix) {
		return b, errors.New("eşleştirme dizesi 'vdsb1.' ile başlamalı")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, PairPrefix))
	if err != nil {
		return b, errors.New("eşleştirme dizesi bozuk (base64)")
	}
	out, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(raw)), 1<<20))
	if err != nil {
		return b, errors.New("eşleştirme dizesi bozuk (sıkıştırma)")
	}
	if err := json.Unmarshal(out, &b); err != nil {
		return b, errors.New("eşleştirme dizesi bozuk (json)")
	}
	if b.V != 1 || b.CA == "" || b.Token == "" || b.Port == 0 {
		return b, errors.New("eşleştirme dizesi eksik veya desteklenmeyen sürüm")
	}
	return b, nil
}

type PairRequest struct {
	Token string `json:"token"`
	CSR   string `json:"csr"`
	Name  string `json:"name"`
}

type PairResponse struct {
	Cert       string `json:"cert"`
	CA         string `json:"ca"`
	ClientName string `json:"client_name"`
	ServerName string `json:"server_name"`
	FP         string `json:"fp"`
}

// ---- exec / jobs ----

type ExecRequest struct {
	Command    string            `json:"command"`
	Shell      string            `json:"shell,omitempty"` // powershell (default) | pwsh | cmd
	Cwd        string            `json:"cwd,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	RunAs      string            `json:"run_as,omitempty"` // user (default) | system
	Background bool              `json:"background,omitempty"`
	Stdin      string            `json:"stdin,omitempty"`
}

type ExecResult struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	RanAs      string `json:"ran_as"`
	Note       string `json:"note,omitempty"`
	JobID      string `json:"job_id,omitempty"`
}

type JobRequest struct {
	Op       string `json:"op"` // list | status | output | kill
	ID       string `json:"id,omitempty"`
	Offset   int64  `json:"offset,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

type JobInfo struct {
	ID        string `json:"id"`
	Command   string `json:"command"`
	Shell     string `json:"shell"`
	RanAs     string `json:"ran_as"`
	State     string `json:"state"` // running | exited | killed
	ExitCode  int    `json:"exit_code"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	Size      int64  `json:"size"`
}

type JobOutput struct {
	JobInfo
	Output     string `json:"output"`
	NextOffset int64  `json:"next_offset"`
}

// ---- files ----

type FileEntry struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // file | dir | link | drive
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time,omitempty"`
	Attrs   string `json:"attrs,omitempty"`
}

type FileList struct {
	Path      string      `json:"path"`
	Entries   []FileEntry `json:"entries"`
	Truncated bool        `json:"truncated,omitempty"`
}

type FileStat struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Type    string `json:"type,omitempty"`
	Size    int64  `json:"size,omitempty"`
	ModTime string `json:"mod_time,omitempty"`
}

type FsOpRequest struct {
	Op        string `json:"op"` // mkdir | delete | move | copy | hash
	Path      string `json:"path"`
	Dest      string `json:"dest,omitempty"`
	Recursive bool   `json:"recursive,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

type FsOpResult struct {
	OK     bool   `json:"ok"`
	Path   string `json:"path,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Count  int    `json:"count,omitempty"`
}

type UploadResult struct {
	OK       bool   `json:"ok"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256,omitempty"`
	Complete bool   `json:"complete"`
	Files    int    `json:"files,omitempty"` // for extract=1
}

// ---- desktop ----

type ScreenshotArgs struct {
	Monitor int    `json:"monitor"` // 0 = whole virtual screen
	MaxEdge int    `json:"max_edge"`
	Format  string `json:"format"` // png | jpeg
	Quality int    `json:"quality"`
	Region  []int  `json:"region,omitempty"` // x,y,w,h in real pixels
	// IfHash is the ScreenMeta.Hash of the picture the caller has: if the screen still looks the same,
	// the answer carries no image, only metadata with Unchanged set. Older agents ignore it.
	IfHash string `json:"if_hash,omitempty"`
	Cursor bool   `json:"cursor"`
}

type ScreenMeta struct {
	Width      int     `json:"width"` // returned image size
	Height     int     `json:"height"`
	OrigWidth  int     `json:"orig_width"` // captured size in real pixels
	OrigHeight int     `json:"orig_height"`
	Scale      float64 `json:"scale"` // returned px per real px
	Left       int     `json:"left"`  // real coordinates of the captured area's top-left
	Top        int     `json:"top"`
	CursorX    int     `json:"cursor_x"`
	CursorY    int     `json:"cursor_y"`
	Mime       string  `json:"mime"`
	Desktop    string  `json:"desktop,omitempty"`
	Blank      bool    `json:"blank,omitempty"`
	Warning    string  `json:"warning,omitempty"`
	Hash       string  `json:"hash,omitempty"`      // identifies the picture (see ScreenshotArgs.IfHash)
	Unchanged  bool    `json:"unchanged,omitempty"` // same picture as IfHash: no image was sent
}

type InputAction struct {
	Type      string   `json:"type"` // move | click | down | up | drag | scroll | text | key | wait
	X         int      `json:"x"`
	Y         int      `json:"y"`
	X2        int      `json:"x2"`
	Y2        int      `json:"y2"`
	Button    string   `json:"button,omitempty"`
	Clicks    int      `json:"clicks,omitempty"`
	Direction string   `json:"direction,omitempty"`
	Amount    int      `json:"amount,omitempty"`
	Text      string   `json:"text,omitempty"`
	Keys      string   `json:"keys,omitempty"`
	Hold      []string `json:"hold,omitempty"`
	DelayMs   int      `json:"delay_ms,omitempty"`
}

type InputRequest struct {
	Actions []InputAction `json:"actions"`
}

type WindowInfo struct {
	HWND       uint64 `json:"hwnd"`
	Title      string `json:"title"`
	PID        uint32 `json:"pid"`
	X          int    `json:"x"`
	Y          int    `json:"y"`
	W          int    `json:"w"`
	H          int    `json:"h"`
	Minimized  bool   `json:"minimized,omitempty"`
	Foreground bool   `json:"foreground,omitempty"`
}

type WindowActionRequest struct {
	HWND   uint64 `json:"hwnd"`
	Action string `json:"action"` // focus | close | minimize | maximize | restore
}

type MonitorInfo struct {
	Index   int  `json:"index"`
	X       int  `json:"x"`
	Y       int  `json:"y"`
	W       int  `json:"w"`
	H       int  `json:"h"`
	Primary bool `json:"primary"`
}

type DisplayInfo struct {
	Virtual  MonitorInfo   `json:"virtual"`
	Monitors []MonitorInfo `json:"monitors"`
	CursorX  int           `json:"cursor_x"`
	CursorY  int           `json:"cursor_y"`
	Desktop  string        `json:"desktop,omitempty"`
	DPI      int           `json:"dpi,omitempty"`
}

type ClipboardRequest struct {
	Text string `json:"text"`
}

// ---- session / info ----

type SessionEntry struct {
	ID      uint32 `json:"id"`
	Station string `json:"station"`
	State   string `json:"state"`
	User    string `json:"user,omitempty"`
}

type HelperStatus struct {
	Mode     string `json:"mode"` // helper | local | none
	Ready    bool   `json:"ready"`
	Session  uint32 `json:"session,omitempty"`
	User     string `json:"user,omitempty"`
	Elevated bool   `json:"elevated,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

type SessionStatus struct {
	Helper   HelperStatus   `json:"helper"`
	Sessions []SessionEntry `json:"sessions"`
	Console  uint32         `json:"console_session"`
}

type Info struct {
	Hostname  string        `json:"hostname"`
	OS        string        `json:"os"`
	Build     string        `json:"build,omitempty"`
	Arch      string        `json:"arch"`
	CPUs      int           `json:"cpus"`
	MemTotal  uint64        `json:"mem_total"`
	MemFree   uint64        `json:"mem_free"`
	UptimeSec uint64        `json:"uptime_sec"`
	Time      string        `json:"time"`
	Disks     []DiskInfo    `json:"disks"`
	Agent     string        `json:"agent_version"`
	Client    string        `json:"client_name,omitempty"`
	Features  Features      `json:"features"`
	Session   SessionStatus `json:"session"`
	IPs       []string      `json:"ips,omitempty"`
	Control   ControlState  `json:"control"`
}

type DiskInfo struct {
	Drive string `json:"drive"`
	Total uint64 `json:"total"`
	Free  uint64 `json:"free"`
}

type Features struct {
	Exec      bool `json:"exec"`
	Files     bool `json:"files"`
	Desktop   bool `json:"desktop"`
	Clipboard bool `json:"clipboard"`
}

// OpError is an application-level failure of a session operation (bad key name,
// no session, ...). Status is the HTTP status the agent should answer with.
type OpError struct {
	Status int
	Msg    string
}

func (e *OpError) Error() string { return e.Msg }

type APIError struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

// ---- live view: activity feed and pause control ----

// HeaderSource tells the agent which front-end a request comes from: "mcp" (an AI agent through
// the MCP server), "cli" (the developer console build) or "viewer" (the app window; passive reads only).
const HeaderSource = "X-Vds-Source"

// Activity is one entry of the agent's in-memory activity feed (what is being done on the VDS).
// A request may produce a "start" entry (published before it runs, so a viewer can show what is
// about to happen) and always an "end" entry; both carry the same ID.
type Activity struct {
	Seq     uint64        `json:"seq"`
	ID      uint64        `json:"id"`
	Time    string        `json:"ts"`
	Phase   string        `json:"phase"` // start | end | event
	Kind    string        `json:"kind"`  // input | screenshot | exec | job | file | clipboard | window | session | control
	Source  string        `json:"source,omitempty"`
	Client  string        `json:"client,omitempty"`
	Summary string        `json:"summary"`
	Actions []InputAction `json:"actions,omitempty"` // kind=input: real-pixel coordinates; typed text is shortened
	Status  int           `json:"status,omitempty"`  // end only: HTTP status
	Ms      int64         `json:"ms,omitempty"`      // end only
	Error   string        `json:"error,omitempty"`   // end only, when Status >= 400
}

// ActivityBatch answers GET /v1/activity. When Reset is true the agent restarted (or the caller
// is too far behind): the caller must discard what it knew and start again from Items.
type ActivityBatch struct {
	Epoch   string       `json:"epoch"`
	Items   []Activity   `json:"items"`
	Last    uint64       `json:"last"` // highest sequence number issued so far
	Reset   bool         `json:"reset,omitempty"`
	Control ControlState `json:"control"`
}

// ControlState is the pause switch. While Paused, the agent refuses everything except status
// reads and the viewer's passive screen reads (HTTP 423, code "paused") and cancels calls in flight.
type ControlState struct {
	Paused bool   `json:"paused"`
	Reason string `json:"reason,omitempty"`
	By     string `json:"by,omitempty"`
	Since  string `json:"since,omitempty"`
}

type ControlRequest struct {
	Paused bool   `json:"paused"`
	Reason string `json:"reason,omitempty"`
}
