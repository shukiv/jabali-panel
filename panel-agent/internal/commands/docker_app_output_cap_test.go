package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHelperOutputChild is the child process the capping tests start. It is
// not a test: it only acts when OUTPUT_CAP_HELPER is set.
func TestHelperOutputChild(t *testing.T) {
	switch os.Getenv("OUTPUT_CAP_HELPER") {
	case "":
		return
	case "stdout1m":
		_, _ = os.Stdout.Write([]byte(strings.Repeat("x", 1<<20)))
	case "flood":
		// 20 MiB in 64 KiB chunks, then a marker that only a run to the end leaves.
		chunk := []byte(strings.Repeat("y", 64<<10))
		for i := 0; i < 320; i++ {
			if _, err := os.Stdout.Write(chunk); err != nil {
				os.Exit(3)
			}
		}
		_ = os.WriteFile(os.Getenv("OUTPUT_CAP_MARKER"), []byte("done"), 0o600)
	case "stderr_then_stdout":
		_, _ = os.Stderr.Write([]byte(strings.Repeat("e", 200<<10)))
		_, _ = os.Stdout.Write([]byte(strings.Repeat("o", 200<<10)))
	case "multibyte":
		// 3-byte runes: a cap that is not a multiple of 3 splits one.
		_, _ = os.Stdout.Write([]byte(strings.Repeat("€", 4<<20)))
	}
	os.Exit(0)
}

func helperCmd(ctx context.Context, mode string, extraEnv ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperOutputChild$")
	cmd.Env = append(append(os.Environ(), "OUTPUT_CAP_HELPER="+mode), extraEnv...)
	return cmd
}

func TestLimitedBuffer_WriteAcrossCapReportsFullLength(t *testing.T) {
	b := &limitedBuffer{max: 4}
	if n, err := b.Write([]byte("ab")); n != 2 || err != nil {
		t.Fatalf("first write = %d, %v", n, err)
	}
	if n, err := b.Write([]byte("cdefgh")); n != 6 || err != nil {
		t.Fatalf("crossing write = %d, %v; want 6, nil", n, err)
	}
	if n, err := b.Write([]byte("ij")); n != 2 || err != nil {
		t.Fatalf("write past the cap = %d, %v; want 2, nil", n, err)
	}
	if got := b.buf.String(); got != "abcd" {
		t.Fatalf("kept %q, want abcd", got)
	}
	if !b.Truncated() {
		t.Fatal("Truncated() = false after discarding bytes")
	}
	exact := &limitedBuffer{max: 3}
	_, _ = exact.Write([]byte("abc"))
	if exact.Truncated() {
		t.Fatal("Truncated() = true when nothing was discarded")
	}
}

// A child that writes more than the cap must still succeed: a short write
// would close the pipe and kill it.
func TestLimitedBuffer_ChildOverCapSucceeds(t *testing.T) {
	buf := &limitedBuffer{max: 64 << 10}
	cmd := helperCmd(context.Background(), "stdout1m")
	cmd.Stdout = buf
	if err := cmd.Run(); err != nil {
		t.Fatalf("child over the cap failed: %v", err)
	}
	if buf.buf.Len() != 64<<10 {
		t.Fatalf("kept %d bytes, want %d", buf.buf.Len(), 64<<10)
	}
	if !buf.Truncated() {
		t.Fatal("Truncated() = false")
	}
}

func TestDockerAppLogs_CapsOutputAndStopsCompose(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "finished")
	// composeCommand rebuilds the child's env from this process's, so the helper
	// settings go there.
	t.Setenv("OUTPUT_CAP_HELPER", "flood")
	t.Setenv("OUTPUT_CAP_MARKER", marker)
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return helperCmd(ctx, "flood")
	}
	t.Cleanup(func() { execCommandContext = prev })

	start := time.Now()
	out, truncated, err := runDockerComposeLogs(context.Background(), t.TempDir(), "logs")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !truncated {
		t.Fatal("truncated = false for 20 MiB of output")
	}
	if len(out) != dockerAppLogsMaxBytes {
		t.Fatalf("len(out) = %d, want %d", len(out), dockerAppLogsMaxBytes)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("compose ran to completion; it must be stopped at the cap")
	}
}

func TestDockerAppLogs_TrimsSplitRune(t *testing.T) {
	t.Setenv("OUTPUT_CAP_HELPER", "multibyte")
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return helperCmd(ctx, "multibyte")
	}
	t.Cleanup(func() { execCommandContext = prev })

	out, truncated, err := runDockerComposeLogs(context.Background(), t.TempDir(), "logs")
	if err != nil || !truncated {
		t.Fatalf("truncated=%v err=%v", truncated, err)
	}
	if !strings.HasSuffix(out, "€") || len(out)%3 != 0 || len(out) > dockerAppLogsMaxBytes {
		t.Fatalf("output ends in a split rune or is over the cap: len=%d", len(out))
	}
}

func TestRunWithStdoutStderr_BothStreamsCapturedWithoutBlocking(t *testing.T) {
	done := make(chan struct{})
	var res execResult
	go func() {
		res = runWithStdoutStderr(helperCmd(context.Background(), "stderr_then_stdout"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("exec blocked on a full stderr pipe")
	}
	if res.ExitCode != 0 || len(res.Stdout) != 200<<10 || len(res.Stderr) != 200<<10 {
		t.Fatalf("exit=%d stdout=%d stderr=%d", res.ExitCode, len(res.Stdout), len(res.Stderr))
	}
	if res.StdoutTruncated || res.StderrTruncated {
		t.Fatal("reported truncation below the cap")
	}
}

func TestRunWithStdoutStderr_FlagsTruncation(t *testing.T) {
	res := runWithStdoutStderr(helperCmd(context.Background(), "flood", "OUTPUT_CAP_MARKER="+filepath.Join(t.TempDir(), "m")))
	if res.ExitCode != 0 || len(res.Stdout) != dockerAppExecMaxBytes || !res.StdoutTruncated || res.StderrTruncated {
		t.Fatalf("exit=%d stdout=%d trunc=%v/%v", res.ExitCode, len(res.Stdout), res.StdoutTruncated, res.StderrTruncated)
	}
}
