// Package ops is the operation dispatcher that runs inside a user session: it is used by the
// helper process (service mode) and in-process by `vdsagent run` (local mode).
package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/agent/desktop"
	"vdsbridge/internal/agent/execs"
	"vdsbridge/internal/agent/ipc"
	"vdsbridge/internal/agent/shot"
	"vdsbridge/internal/memx"
	"vdsbridge/internal/proto"
)

// RunHelper serves the helper protocol on in/out (the inherited pipes) until in is closed.
// Nothing but protocol frames may be written to out.
func RunHelper(ctx context.Context, d *Dispatcher, in io.Reader, out io.Writer) error {
	desktop.InitProcess()
	if h, err := os.UserHomeDir(); err == nil {
		_ = os.Chdir(h) // default working directory for commands: the user's profile
	}
	return ipc.Serve(ctx, in, out, d.Handle, SelfStatus("helper"))
}

// Dispatcher executes session-bound operations.
type Dispatcher struct {
	Jobs      *execs.Jobs
	MaxOutput int
	TempDir   string

	deskMu sync.Mutex // one desktop operation at a time: input must finish before the next capture
}

// New creates a dispatcher whose background jobs live under jobsDir.
func New(jobsDir string, maxOutput int) *Dispatcher {
	if maxOutput <= 0 {
		maxOutput = execs.DefaultMaxOutput
	}
	return &Dispatcher{
		Jobs:      execs.NewJobs("u", jobsDir, "user"),
		MaxOutput: maxOutput,
		TempDir:   filepath.Join(jobsDir, "tmp"),
	}
}

func bad(format string, a ...any) error {
	return &proto.OpError{Status: http.StatusBadRequest, Msg: fmt.Sprintf(format, a...)}
}

func notFound(err error) error {
	return &proto.OpError{Status: http.StatusNotFound, Msg: err.Error()}
}

func decode(args json.RawMessage, v any) error {
	if len(args) == 0 || string(args) == "null" {
		return nil
	}
	if err := json.Unmarshal(args, v); err != nil {
		return bad("geçersiz argüman: %v", err)
	}
	return nil
}

func spec(d *Dispatcher, r proto.ExecRequest) (execs.Spec, error) {
	if strings.TrimSpace(r.Command) == "" {
		return execs.Spec{}, bad("command boş")
	}
	timeout := time.Duration(r.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = execs.DefaultTimeout
	}
	if timeout > execs.MaxTimeout {
		timeout = execs.MaxTimeout
	}
	return execs.Spec{
		Command: r.Command, Shell: r.Shell, Cwd: r.Cwd, Env: r.Env, Timeout: timeout,
		Stdin: r.Stdin, MaxOutput: d.MaxOutput, TempDir: d.TempDir,
	}, nil
}

func marshal(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// Handle runs one operation. The result is JSON plus an optional binary payload (screenshots).
func (d *Dispatcher) Handle(ctx context.Context, op string, args json.RawMessage, data []byte) (json.RawMessage, []byte, error) {
	switch op {
	case "input", "display", "windows", "window_action", "clipboard_get", "clipboard_set":
		d.deskMu.Lock()
		defer d.deskMu.Unlock()
	}
	if op != "ping" && op != "screenshot" {
		memx.Touch()
	}
	switch op {
	case "ping":
		raw, err := marshal(map[string]any{"ok": true, "pid": os.Getpid()})
		return raw, nil, err

	case "exec":
		var r proto.ExecRequest
		if err := decode(args, &r); err != nil {
			return nil, nil, err
		}
		sp, err := spec(d, r)
		if err != nil {
			return nil, nil, err
		}
		res := execs.Run(ctx, sp)
		res.RanAs = "user"
		raw, err := marshal(res)
		return raw, nil, err

	case "job_start":
		var r proto.ExecRequest
		if err := decode(args, &r); err != nil {
			return nil, nil, err
		}
		sp, err := spec(d, r)
		if err != nil {
			return nil, nil, err
		}
		ji, err := d.Jobs.Start(sp)
		if err != nil {
			return nil, nil, bad("%v", err)
		}
		raw, err := marshal(ji)
		return raw, nil, err

	case "job_list":
		l := d.Jobs.List()
		if l == nil {
			l = []proto.JobInfo{}
		}
		raw, err := marshal(l)
		return raw, nil, err

	case "job_status", "job_output", "job_kill":
		var r proto.JobRequest
		if err := decode(args, &r); err != nil {
			return nil, nil, err
		}
		if r.ID == "" {
			return nil, nil, bad("id gerekli")
		}
		switch op {
		case "job_status":
			ji, err := d.Jobs.Status(r.ID)
			if err != nil {
				return nil, nil, notFound(err)
			}
			raw, err := marshal(ji)
			return raw, nil, err
		case "job_output":
			jo, err := d.Jobs.Output(r.ID, r.Offset, r.MaxBytes)
			if err != nil {
				return nil, nil, notFound(err)
			}
			raw, err := marshal(jo)
			return raw, nil, err
		default:
			if err := d.Jobs.Kill(r.ID); err != nil {
				return nil, nil, &proto.OpError{Status: http.StatusConflict, Msg: err.Error()}
			}
			raw, err := marshal(map[string]any{"ok": true})
			return raw, nil, err
		}

	case "screenshot":
		var a proto.ScreenshotArgs
		if err := decode(args, &a); err != nil {
			return nil, nil, err
		}
		// only reading the screen has to wait its turn; encoding does not hold up the next action
		d.deskMu.Lock()
		meta, img, err := desktop.Capture(a)
		d.deskMu.Unlock()
		if err != nil {
			return nil, nil, err
		}
		data, err := shot.Encode(a, &meta, img)
		if err != nil {
			return nil, nil, err
		}
		if !meta.Unchanged { // watching a still screen does not count as work
			memx.Touch()
		}
		raw, err := marshal(meta)
		return raw, data, err

	case "input":
		var r proto.InputRequest
		if err := decode(args, &r); err != nil {
			return nil, nil, err
		}
		res, err := desktop.InputContext(ctx, r.Actions)
		if err != nil {
			return nil, nil, err
		}
		raw, err := marshal(res)
		return raw, nil, err

	case "display":
		raw, err := marshal(desktop.Display())
		return raw, nil, err

	case "windows":
		ws := desktop.Windows()
		if ws == nil {
			ws = []proto.WindowInfo{}
		}
		raw, err := marshal(ws)
		return raw, nil, err

	case "window_action":
		var r proto.WindowActionRequest
		if err := decode(args, &r); err != nil {
			return nil, nil, err
		}
		if err := desktop.WindowAction(r); err != nil {
			return nil, nil, err
		}
		raw, err := marshal(map[string]any{"ok": true})
		return raw, nil, err

	case "clipboard_get":
		t, err := desktop.ClipboardGet()
		if err != nil {
			return nil, nil, err
		}
		raw, err := marshal(proto.ClipboardRequest{Text: t})
		return raw, nil, err

	case "clipboard_set":
		var r proto.ClipboardRequest
		if err := decode(args, &r); err != nil {
			return nil, nil, err
		}
		if err := desktop.ClipboardSet(r.Text); err != nil {
			return nil, nil, err
		}
		raw, err := marshal(map[string]any{"ok": true})
		return raw, nil, err
	}
	return nil, nil, bad("bilinmeyen işlem: %s", op)
}

// SelfStatus describes the current process as a session-bound executor.
func SelfStatus(mode string) proto.HelperStatus {
	st := proto.HelperStatus{Mode: mode, Ready: true, PID: os.Getpid()}
	var sid uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &sid); err == nil {
		st.Session = sid
	}
	if tok := windows.GetCurrentProcessToken(); tok != 0 {
		st.Elevated = tok.IsElevated()
		if u, err := tok.GetTokenUser(); err == nil {
			if acc, dom, _, err := u.User.Sid.LookupAccount(""); err == nil {
				st.User = dom + `\` + acc
			}
		}
	}
	return st
}

// Local is an in-process Backend (used by `vdsagent run`).
type Local struct {
	D *Dispatcher
}

func (l *Local) Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error) {
	var raw json.RawMessage
	switch a := args.(type) {
	case nil:
	case json.RawMessage:
		raw = a
	default:
		b, err := json.Marshal(a)
		if err != nil {
			return nil, nil, err
		}
		raw = b
	}
	return l.D.Handle(ctx, op, raw, data)
}

func (l *Local) Ensure(context.Context, time.Duration) error { return nil }

func (l *Local) Status() proto.HelperStatus { return SelfStatus("local") }
