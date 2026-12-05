package viewer

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
)

// A recording is a folder:
//
//	session.json     profile, VDS address, start time
//	events.jsonl     one line per event: {"t":<ms since start>,"k":"activity|frame|control|conn|desktop","v":{...}}
//	frames/NNNNNN.jpg  screen images (only when the screen changed, at most one per second)
//
// The lines are exactly the events the live page receives, so a replay is the same page fed from
// the file. Typed text is replaced by its length: a recording must not become a keylogger.
// Screens can still show secrets: recordings live under the client folder, which the MCP file
// tools may never read, and are opt-in.

func defaultRecordDir() string { return filepath.Join(client.ClientHome(), "recordings") }

type recorder struct {
	mu        sync.Mutex
	dir       string
	f         *os.File
	w         *bufio.Writer
	start     time.Time
	lastFrame time.Time
	bytes     int64
	cap       int64
	frames    int
	note      string
	closed    bool
}

func newRecorder(base, name, host string, cap int64) (*recorder, error) {
	stamp := time.Now().Format("20060102-150405")
	dir := filepath.Join(base, fmt.Sprintf("%s-%s", safeName(name), stamp))
	if err := os.MkdirAll(filepath.Join(dir, "frames"), 0o700); err != nil {
		return nil, err
	}
	meta, _ := json.MarshalIndent(map[string]any{"profile": name, "host": host, "started": time.Now().Format(time.RFC3339), "version": proto.Version}, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "session.json"), meta, 0o600); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &recorder{dir: dir, f: f, w: bufio.NewWriterSize(f, 64<<10), start: time.Now(), cap: cap}, nil
}

func safeName(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	if len(out) == 0 {
		return "vds"
	}
	return string(out)
}

// redact removes typed text from an activity payload before it is written down.
func redact(data any) any {
	var a rxActivity
	switch d := data.(type) {
	case rxActivity:
		a = d
	case json.RawMessage:
		var p rxActivity
		if json.Unmarshal(d, &p) != nil || p.Kind == "" {
			return data
		}
		a = p
	default:
		return data
	}
	if len(a.Actions) == 0 {
		return a
	}
	acts := make([]proto.InputAction, len(a.Actions))
	copy(acts, a.Actions)
	for i := range acts {
		if acts[i].Text != "" {
			acts[i].Text = fmt.Sprintf("[%d karakter]", utf8.RuneCountInString(acts[i].Text))
		}
	}
	a.Actions = acts
	return a
}

func (r *recorder) event(kind string, data any) {
	if kind == "activity" {
		data = redact(data)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	line, _ := json.Marshal(struct {
		T int64           `json:"t"`
		K string          `json:"k"`
		V json.RawMessage `json:"v"`
	}{time.Since(r.start).Milliseconds(), kind, raw})
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	n, _ := r.w.Write(append(line, '\n'))
	_ = r.w.Flush() // events are sparse; flushing each keeps a killed viewer's recording complete
	r.bytes += int64(n)
	r.checkCap()
}

// frame stores a changed screen image (at most one per second).
func (r *recorder) frame(n uint64, img []byte, meta proto.ScreenMeta) {
	r.mu.Lock()
	if r.closed || (!r.lastFrame.IsZero() && time.Since(r.lastFrame) < time.Second) {
		r.mu.Unlock()
		return
	}
	r.lastFrame = time.Now()
	path := filepath.Join(r.dir, "frames", fmt.Sprintf("%06d.jpg", n))
	err := os.WriteFile(path, img, 0o600)
	if err == nil {
		r.bytes += int64(len(img))
		r.frames++
	} else {
		r.note = "kare yazılamadı: " + err.Error()
		r.closed = true
	}
	r.checkCap()
	r.mu.Unlock()
	if err == nil {
		r.event("frame", frameMsg{N: n, Meta: meta, Changed: true})
	}
}

func (r *recorder) checkCap() {
	if r.cap > 0 && r.bytes >= r.cap && !r.closed {
		r.note = "kayıt boyut sınırına ulaştı (" + humanBytes(r.cap) + "); durduruldu"
		r.closed = true
	}
}

func (r *recorder) status() recMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	return recMsg{On: !r.closed, Dir: r.dir, Frames: r.frames, Bytes: r.bytes, Note: r.note}
}

func (r *recorder) close() recMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w != nil {
		_ = r.w.Flush()
		_ = r.f.Close()
		r.w = nil
	}
	r.closed = true
	return recMsg{On: false, Dir: r.dir, Frames: r.frames, Bytes: r.bytes, Note: r.note}
}

// ---- replay ----

func (v *Viewer) handleReplayEvents(w http.ResponseWriter, r *http.Request) {
	if v.opt.ReplayDir == "" {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(v.opt.ReplayDir, "events.jsonl"))
	if err != nil {
		http.Error(w, "events.jsonl açılamadı", http.StatusNotFound)
		return
	}
	defer f.Close()
	var meta map[string]any
	if b, err := os.ReadFile(filepath.Join(v.opt.ReplayDir, "session.json")); err == nil {
		_ = json.Unmarshal(b, &meta)
	}
	var events []json.RawMessage
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		if json.Valid(line) {
			events = append(events, line)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": meta, "events": events})
}

func (v *Viewer) handleReplayFrame(w http.ResponseWriter, r *http.Request) {
	if v.opt.ReplayDir == "" {
		http.NotFound(w, r)
		return
	}
	n, err := strconv.ParseUint(r.URL.Query().Get("n"), 10, 64)
	if err != nil {
		http.Error(w, "geçersiz kare", http.StatusBadRequest)
		return
	}
	b, err := os.ReadFile(filepath.Join(v.opt.ReplayDir, "frames", fmt.Sprintf("%06d.jpg", n)))
	if err != nil {
		http.Error(w, "kare yok", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(b)
}

// ReplayInfo describes a recording folder for the command line.
func ReplayInfo(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err != nil {
		return "", fmt.Errorf("%s bir kayıt klasörü değil (session.json yok): %w", dir, err)
	}
	var m struct {
		Profile string `json:"profile"`
		Host    string `json:"host"`
		Started string `json:"started"`
	}
	_ = json.Unmarshal(b, &m)
	return fmt.Sprintf("%s (%s), başlangıç %s", m.Profile, m.Host, m.Started), nil
}
