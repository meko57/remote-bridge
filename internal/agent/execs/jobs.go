package execs

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"vdsbridge/internal/proto"
)

// Jobs manages background commands whose combined output goes to a log file.
type Jobs struct {
	prefix string
	dir    string
	mu     sync.Mutex
	m      map[string]*job
	ranAs  string
}

type job struct {
	info    proto.JobInfo
	jh      *jobHandle
	logPath string
	killed  bool
	done    chan struct{}
}

// NewJobs creates a manager. prefix distinguishes job id namespaces ("s" system, "u" user session).
func NewJobs(prefix, dir, ranAs string) *Jobs {
	_ = os.MkdirAll(dir, 0o700)
	j := &Jobs{prefix: prefix, dir: dir, m: map[string]*job{}, ranAs: ranAs}
	j.loadHistory()
	return j
}

func (j *Jobs) loadHistory() {
	ents, _ := os.ReadDir(j.dir)
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), j.prefix+"-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(j.dir, e.Name()))
		if err != nil {
			continue
		}
		var info proto.JobInfo
		if json.Unmarshal(b, &info) != nil || info.ID == "" {
			continue
		}
		if info.State == "running" {
			info.State = "lost" // agent restarted while it ran
		}
		jb := &job{info: info, logPath: filepath.Join(j.dir, info.ID+".log"), done: make(chan struct{})}
		close(jb.done)
		j.m[info.ID] = jb
	}
}

func (j *Jobs) saveMeta(jb *job) {
	b, _ := json.Marshal(jb.info)
	_ = os.WriteFile(filepath.Join(j.dir, jb.info.ID+".json"), b, 0o600)
}

func newID(prefix string) string {
	b := make([]byte, 3)
	rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func (j *Jobs) Start(spec Spec) (proto.JobInfo, error) {
	spec.TempDir = filepath.Join(j.dir, "tmp")
	cmd, cleanup, err := Build(spec)
	if err != nil {
		return proto.JobInfo{}, err
	}
	id := newID(j.prefix)
	logPath := filepath.Join(j.dir, id+".log")
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		cleanup()
		return proto.JobInfo{}, err
	}
	cmd.Stdout, cmd.Stderr = lf, lf
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}
	if err := cmd.Start(); err != nil {
		lf.Close()
		cleanup()
		return proto.JobInfo{}, fmt.Errorf("başlatılamadı: %w", err)
	}
	shell := spec.Shell
	if shell == "" {
		shell = "powershell"
	}
	cmdText := spec.Command
	if len(cmdText) > 300 {
		cmdText = cmdText[:300] + "…"
	}
	jb := &job{
		info: proto.JobInfo{ID: id, Command: cmdText, Shell: shell, RanAs: j.ranAs, State: "running",
			StartedAt: time.Now().UTC().Format(time.RFC3339)},
		jh:      newJobFor(cmd.Process.Pid),
		logPath: logPath,
		done:    make(chan struct{}),
	}
	j.mu.Lock()
	j.m[id] = jb
	j.mu.Unlock()
	j.saveMeta(jb)

	var timer *time.Timer
	if spec.Timeout > 0 {
		timer = time.AfterFunc(spec.Timeout, func() {
			j.mu.Lock()
			jb.killed = true
			j.mu.Unlock()
			killTree(cmd, jb.jh)
		})
	}
	go func() {
		err := cmd.Wait()
		if timer != nil {
			timer.Stop()
		}
		lf.Close()
		cleanup()
		j.mu.Lock()
		jb.info.EndedAt = time.Now().UTC().Format(time.RFC3339)
		if cmd.ProcessState != nil {
			jb.info.ExitCode = cmd.ProcessState.ExitCode()
		} else if err != nil {
			jb.info.ExitCode = -1
		}
		if jb.killed {
			jb.info.State = "killed"
		} else {
			jb.info.State = "exited"
		}
		j.mu.Unlock()
		jb.jh.close()
		j.saveMeta(jb)
		close(jb.done)
	}()
	return j.snapshot(jb), nil
}

func (j *Jobs) snapshot(jb *job) proto.JobInfo {
	j.mu.Lock()
	info := jb.info
	j.mu.Unlock()
	if st, err := os.Stat(jb.logPath); err == nil {
		info.Size = st.Size()
	}
	return info
}

func (j *Jobs) get(id string) (*job, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	jb, ok := j.m[id]
	if !ok {
		return nil, fmt.Errorf("iş bulunamadı: %s", id)
	}
	return jb, nil
}

func (j *Jobs) Status(id string) (proto.JobInfo, error) {
	jb, err := j.get(id)
	if err != nil {
		return proto.JobInfo{}, err
	}
	return j.snapshot(jb), nil
}

func (j *Jobs) Output(id string, offset int64, max int) (proto.JobOutput, error) {
	jb, err := j.get(id)
	if err != nil {
		return proto.JobOutput{}, err
	}
	if max <= 0 || max > 1<<20 {
		max = 64 << 10
	}
	out := proto.JobOutput{JobInfo: j.snapshot(jb)}
	f, err := os.Open(jb.logPath)
	if err != nil {
		return out, nil
	}
	defer f.Close()
	if offset < 0 { // negative: tail
		if st, e := f.Stat(); e == nil {
			offset = st.Size() + offset
			if offset < 0 {
				offset = 0
			}
		}
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return out, err
	}
	buf := make([]byte, max)
	n, _ := io.ReadFull(f, buf)
	buf = buf[:n]
	// do not split a multi-byte rune at the end
	end := len(buf)
	for i := 0; i < 3 && end > 0 && !utf8.Valid(buf[:end]); i++ {
		end--
	}
	if !utf8.Valid(buf[:end]) {
		end = len(buf)
	}
	out.Output = DecodeOutput(buf[:end], isCmd(jb.info.Shell))
	out.NextOffset = offset + int64(end)
	return out, nil
}

func (j *Jobs) Kill(id string) error {
	jb, err := j.get(id)
	if err != nil {
		return err
	}
	select {
	case <-jb.done:
		return errors.New("iş zaten bitmiş")
	default:
	}
	j.mu.Lock()
	jb.killed = true
	j.mu.Unlock()
	if jb.jh != nil {
		jb.jh.kill()
	}
	return nil
}

func (j *Jobs) List() []proto.JobInfo {
	j.mu.Lock()
	var all []*job
	for _, jb := range j.m {
		all = append(all, jb)
	}
	j.mu.Unlock()
	out := make([]proto.JobInfo, 0, len(all))
	for _, jb := range all {
		out = append(out, j.snapshot(jb))
	}
	sort.Slice(out, func(a, b int) bool { return out[a].StartedAt > out[b].StartedAt })
	if len(out) > 100 {
		out = out[:100]
	}
	return out
}

// Prune deletes finished jobs older than maxAge.
func (j *Jobs) Prune(maxAge time.Duration) {
	cutoff := time.Now().Add(-maxAge)
	j.mu.Lock()
	defer j.mu.Unlock()
	for id, jb := range j.m {
		if jb.info.State == "running" {
			continue
		}
		t, err := time.Parse(time.RFC3339, jb.info.StartedAt)
		if err == nil && t.Before(cutoff) {
			os.Remove(filepath.Join(j.dir, id+".log"))
			os.Remove(filepath.Join(j.dir, id+".json"))
			delete(j.m, id)
		}
	}
}
