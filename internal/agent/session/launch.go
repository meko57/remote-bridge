package session

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/agent/ipc"
	"vdsbridge/internal/proto"
)

// helperProc is a running helper in a user session.
type helperProc struct {
	conn    *ipc.Conn
	proc    windows.Handle
	job     windows.Handle
	pid     uint32
	session uint32
	hello   proto.HelperStatus

	once sync.Once
}

// stop asks the helper to exit (closing its stdin), then makes sure it is gone.
func (h *helperProc) stop() {
	h.once.Do(func() {
		h.conn.Close()
		if ev, _ := windows.WaitForSingleObject(h.proc, 3000); ev != windows.WAIT_OBJECT_0 {
			_ = windows.TerminateProcess(h.proc, 1)
			_, _ = windows.WaitForSingleObject(h.proc, 2000)
		}
		windows.CloseHandle(h.proc)
		windows.CloseHandle(h.job) // kill-on-close: takes down anything the helper left behind
	})
}

// primaryToken returns a primary token for the session user, elevated when possible.
func primaryToken(user windows.Token, wantElevated bool) (tok windows.Token, elevated bool, err error) {
	src := user
	elevated = user.IsElevated()
	var linked windows.Token
	if wantElevated && !elevated {
		// UAC-filtered administrator: the elevated twin is the "linked" token.
		if lt, lerr := user.GetLinkedToken(); lerr == nil {
			linked = lt
			src = lt
			elevated = lt.IsElevated()
		}
	}
	err = windows.DuplicateTokenEx(src, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &tok)
	if linked != 0 {
		linked.Close()
	}
	if err != nil {
		return 0, false, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	return tok, elevated, nil
}

func closeAll(hs ...windows.Handle) {
	for _, h := range hs {
		if h != 0 && h != windows.InvalidHandle {
			windows.CloseHandle(h)
		}
	}
}

// launchHelper starts `exe helper` in session sid with the user's (elevated) token and connects
// to it over two anonymous pipes. Only SYSTEM (SeTcbPrivilege) can do this.
func launchHelper(sid uint32, exe, home string, wantElevated bool, logPath string) (*helperProc, error) {
	var utok windows.Token
	if err := windows.WTSQueryUserToken(sid, &utok); err != nil {
		return nil, fmt.Errorf("oturum %d için kullanıcı belirteci alınamadı (servis SYSTEM olarak çalışmalı): %w", sid, err)
	}
	defer utok.Close()
	tok, elevated, err := primaryToken(utok, wantElevated)
	if err != nil {
		return nil, err
	}
	defer tok.Close()

	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err != nil {
		return nil, fmt.Errorf("ortam bloğu oluşturulamadı: %w", err)
	}
	defer windows.DestroyEnvironmentBlock(env)

	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var inR, inW, outR, outW, logH windows.Handle
	cleanup := func() { closeAll(inR, inW, outR, outW, logH) }
	if err := windows.CreatePipe(&inR, &inW, sa, 0); err != nil {
		return nil, fmt.Errorf("boru oluşturulamadı: %w", err)
	}
	if err := windows.CreatePipe(&outR, &outW, sa, 0); err != nil {
		cleanup()
		return nil, fmt.Errorf("boru oluşturulamadı: %w", err)
	}
	// the service's own ends must not leak into the helper
	_ = windows.SetHandleInformation(inW, windows.HANDLE_FLAG_INHERIT, 0)
	_ = windows.SetHandleInformation(outR, windows.HANDLE_FLAG_INHERIT, 0)

	_ = os.MkdirAll(filepath.Dir(logPath), 0o700)
	if lp, err := windows.UTF16PtrFromString(logPath); err == nil {
		logH, _ = windows.CreateFile(lp, windows.FILE_APPEND_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sa, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if logH == windows.InvalidHandle {
			logH = 0
		}
	}
	stderrH := logH
	if stderrH == 0 {
		stderrH = outW // never reached in practice; keeps the handle list valid
	}

	handles := []windows.Handle{inR, outW}
	if logH != 0 {
		handles = append(handles, logH)
	}
	al, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("öznitelik listesi: %w", err)
	}
	defer al.Delete()
	if err := al.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		cleanup()
		return nil, fmt.Errorf("devralınan tutamaç listesi: %w", err)
	}

	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)
	si := windows.StartupInfoEx{ProcThreadAttributeList: al.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_HIDE
	si.Desktop = desktop
	si.StdInput, si.StdOutput, si.StdErr = inR, outW, stderrH

	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, "helper", "--home", home}))
	if err != nil {
		cleanup()
		return nil, err
	}
	exe16, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		cleanup()
		return nil, err
	}
	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_NO_WINDOW)
	if err := windows.CreateProcessAsUser(tok, exe16, cmdline, nil, nil, true, flags, env, nil, &si.StartupInfo, &pi); err != nil {
		cleanup()
		return nil, fmt.Errorf("CreateProcessAsUser (oturum %d): %w", sid, err)
	}
	windows.CloseHandle(pi.Thread)
	// the helper owns its ends now; drop ours so that EOF propagates when it dies
	closeAll(inR, outW, logH)
	inR, outW, logH = 0, 0, 0

	hp := &helperProc{proc: pi.Process, pid: pi.ProcessId, session: sid}
	if job, err := newKillOnCloseJob(pi.Process); err == nil {
		hp.job = job
	}
	wr := os.NewFile(uintptr(inW), "helper-stdin")
	rd := os.NewFile(uintptr(outR), "helper-stdout")
	hp.conn = ipc.NewConn(rd, wr, multiCloser{wr, rd})

	hello, err := hp.conn.Hello(30 * time.Second)
	if err != nil {
		hp.stop()
		return nil, err
	}
	hello.Mode = "helper"
	hello.Ready = true
	hello.Session = sid
	hello.PID = int(pi.ProcessId)
	hello.Elevated = hello.Elevated || elevated
	hp.hello = hello
	return hp, nil
}

type multiCloser []*os.File

func (m multiCloser) Close() error {
	var first error
	for _, f := range m {
		if err := f.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func newKillOnCloseJob(proc windows.Handle) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}
