package commands

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

// floodScript writes 1 MiB to stdout and to stderr.
const floodScript = `head -c 1048576 /dev/zero | tr '\0' x; head -c 1048576 /dev/zero | tr '\0' y >&2`

func TestTailWriter_BufferNeverPassesTheCap(t *testing.T) {
	w := &tailWriter{max: 1024}
	big := []byte(strings.Repeat("a", 10*1024))
	if n, err := w.Write(big); n != len(big) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	for i := 0; i < 50; i++ {
		_, _ = w.Write([]byte(strings.Repeat("b", 700)))
	}
	if len(w.buf) != 1024 || cap(w.buf) > 1024 {
		t.Fatalf("len=%d cap=%d, want both within the 1024 cap", len(w.buf), cap(w.buf))
	}
	if !w.truncated || !strings.HasPrefix(w.text(), truncatedMarker) {
		t.Fatalf("text must start with the marker; got %.20q", w.text())
	}
	if len(w.text()) > 1024+len(truncatedMarker) {
		t.Fatalf("text is %d bytes", len(w.text()))
	}
}

func TestTailWriter_ShortOutputIsUntouched(t *testing.T) {
	w := &tailWriter{max: 64}
	_, _ = w.Write([]byte("hello\n"))
	if got := w.text(); got != "hello\n" {
		t.Fatalf("text = %q", got)
	}
}

func TestCronRunNow_DirectRunOutputIsCapped(t *testing.T) {
	f := &cronExecFake{showFails: true}
	f.install(t)
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "runuser" || name == "systemd-run" {
			return exec.CommandContext(ctx, "sh", "-c", floodScript)
		}
		return exec.CommandContext(ctx, "true")
	}

	out, err := runNowAs(t, context.Background(), nil)
	if err != nil {
		t.Fatalf("run_now: %v", err)
	}
	for _, k := range []string{"stdout", "stderr"} {
		s, _ := out[k].(string)
		if len(s) == 0 || len(s) > runOutputTailMax+len(truncatedMarker) {
			t.Fatalf("%s is %d bytes, cap is %d", k, len(s), runOutputTailMax)
		}
	}
}

func TestRunAsUserInSlice_OutputIsCapped(t *testing.T) {
	scopeExec(t, floodScript)
	out, err := runAsUserInSlice(context.Background(), "01APP", "alice", "", "/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 || len(out) > runOutputTailMax+len(truncatedMarker) {
		t.Fatalf("output is %d bytes, cap is %d", len(out), runOutputTailMax)
	}
}

func TestRunAsUserInDir_OutputIsCapped(t *testing.T) {
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", floodScript)
	}
	t.Cleanup(func() { execCommandContext = prev })
	out, err := runAsUserInDir(context.Background(), "alice", "", "/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 || len(out) > runOutputTailMax+len(truncatedMarker) {
		t.Fatalf("output is %d bytes, cap is %d", len(out), runOutputTailMax)
	}
}

func TestCronRunNow_DirectRunNeverResolvesRunuserFromTheTenantPath(t *testing.T) {
	f := &cronExecFake{showFails: true}
	f.install(t)
	out, err := runNowAs(t, context.Background(), nil)
	if err != nil || out == nil {
		t.Fatalf("run_now: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c[0] == "systemd-run" && !argsHave(c[1:], runuserBin) {
			t.Fatalf("systemd-run must name runuser by absolute path: %q", c)
		}
		if argsHave(c, "runuser") {
			t.Fatalf("runuser must not be started by bare name: %q", c)
		}
	}
}
