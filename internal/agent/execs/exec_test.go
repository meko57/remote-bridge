package execs

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPowerShellUnicodeAndExitCode(t *testing.T) {
	r := Run(context.Background(), Spec{Command: "Write-Output 'merhaba çğüşıö 你好'"})
	if r.ExitCode != 0 || !strings.Contains(r.Stdout, "merhaba çğüşıö 你好") {
		t.Fatalf("unexpected: %+v", r)
	}
	r = Run(context.Background(), Spec{Command: "cmd /c exit 5"})
	if r.ExitCode != 5 {
		t.Fatalf("native exit code lost: %+v", r)
	}
	r = Run(context.Background(), Spec{Command: "Write-Error 'boom'; exit 0"})
	if !strings.Contains(r.Stderr, "boom") {
		t.Fatalf("stderr not captured: %+v", r)
	}
}

func TestCmdShell(t *testing.T) {
	// cmd builtins write the OEM code page, so use letters that exist in both CP437 (CI runners)
	// and CP857 (Turkish Windows); a letter like ğ would be best-fit converted on an English OEM page.
	r := Run(context.Background(), Spec{Shell: "cmd", Command: "echo selam çé& exit /b 3"})
	if r.ExitCode != 3 || !strings.Contains(r.Stdout, "selam çé") {
		t.Fatalf("unexpected: %+v", r)
	}
}

func TestTimeoutKillsTree(t *testing.T) {
	start := time.Now()
	r := Run(context.Background(), Spec{Command: "Start-Process -NoNewWindow ping -ArgumentList '-n','30','127.0.0.1'; Start-Sleep 30", Timeout: 1500 * time.Millisecond})
	if !r.TimedOut {
		t.Fatalf("expected timeout: %+v", r)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("timeout took too long: %s", time.Since(start))
	}
}

func TestOutputCap(t *testing.T) {
	r := Run(context.Background(), Spec{Command: "1..30000 | ForEach-Object { 'satir-' + $_ + '-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx' }", MaxOutput: 100 << 10, Timeout: 60 * time.Second})
	if !r.Truncated || len(r.Stdout) > 120<<10 {
		t.Fatalf("cap failed: truncated=%v len=%d", r.Truncated, len(r.Stdout))
	}
	if !strings.Contains(r.Stdout, "satir-1-") || !strings.Contains(r.Stdout, "satir-30000-") {
		t.Fatal("head and tail must both be kept")
	}
}

func TestLongScriptIsStaged(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 600; i++ {
		sb.WriteString("$x" + "abcdefghij" + " = 1;\n")
	}
	sb.WriteString("Write-Output 'uzun-bitti'")
	r := Run(context.Background(), Spec{Command: sb.String(), TempDir: t.TempDir()})
	if r.ExitCode != 0 || !strings.Contains(r.Stdout, "uzun-bitti") {
		t.Fatalf("long script failed: %+v", r)
	}
}

func TestBackgroundJobs(t *testing.T) {
	j := NewJobs("t", t.TempDir(), "user")
	info, err := j.Start(Spec{Command: "1..3 | ForEach-Object { Write-Output \"adim $_\"; Start-Sleep -Milliseconds 150 }"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := j.Status(info.ID)
		if st.State != "running" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	out, err := j.Output(info.ID, 0, 0)
	if err != nil || out.State != "exited" || !strings.Contains(out.Output, "adim 3") {
		t.Fatalf("job output: %+v err=%v", out, err)
	}
	// incremental read
	part, _ := j.Output(info.ID, out.NextOffset, 0)
	if part.Output != "" {
		t.Fatalf("expected nothing new, got %q", part.Output)
	}

	long, _ := j.Start(Spec{Command: "Start-Sleep 60"})
	time.Sleep(500 * time.Millisecond)
	if err := j.Kill(long.ID); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := j.Status(long.ID)
		if st.State == "killed" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("job was not killed")
}
