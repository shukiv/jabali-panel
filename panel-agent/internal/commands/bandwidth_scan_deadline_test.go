package commands

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// slowStream makes the streaming pass run until its context ends.
func slowStream(t *testing.T) {
	t.Helper()
	prev := streamScanLogFn
	streamScanLogFn = func(ctx context.Context, _ string) (bandwidthDomainStats, error) {
		<-ctx.Done()
		return bandwidthDomainStats{}, ctx.Err()
	}
	t.Cleanup(func() { streamScanLogFn = prev })
}

// goaccess times out and the streaming pass is slow: the handler still
// replies before its own deadline (minus the slack), with the log pending.
func TestBandwidthScanDay_SlowStreamRepliesBeforeDeadline(t *testing.T) {
	dir := resumeEnv(t, func(ctx context.Context, _ []string) *exec.Cmd {
		return exec.CommandContext(ctx, "sleep", "5")
	})
	slowStream(t)
	mustWriteFile(t, filepath.Join(dir, "big.example-access.log.1"), []byte("x\n"))

	const limit = time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	start := time.Now()
	got := scanDir(t, ctx, dir)
	elapsed := time.Since(start)

	if elapsed >= limit-bandwidthDeadlineSlack/2 {
		t.Fatalf("handler took %v with a %v deadline and %v slack; it must reply before the deadline", elapsed, limit, bandwidthDeadlineSlack)
	}
	if len(got.Pending) != 1 || got.Pending[0] != "big.example" || len(got.Skipped) != 0 || len(got.Stats) != 0 {
		t.Fatalf("response %+v, want big.example pending only", got)
	}
}

// After a goaccess timeout the next call for the same file goes straight to
// the streaming pass and returns its stats.
func TestBandwidthScanDay_TimeoutRemembered(t *testing.T) {
	runs := 0
	dir := resumeEnv(t, func(ctx context.Context, _ []string) *exec.Cmd {
		runs++
		return exec.CommandContext(ctx, "sleep", "5")
	})
	mustWriteFile(t, filepath.Join(dir, "big.example-access.log.1"), []byte(
		`1.2.3.4 - - [24/Dec/2026:10:00:00 +0000] "GET / HTTP/1.1" 200 1000 "-" "ua"`+"\n"))

	slowStream(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	first := scanDir(t, ctx, dir)
	cancel()
	if len(first.Pending) != 1 || runs != 1 {
		t.Fatalf("first call: pending %v, goaccess runs %d; want 1 pending, 1 run", first.Pending, runs)
	}

	streamScanLogFn = streamScanLog
	second := scanDir(t, context.Background(), dir)
	if runs != 1 {
		t.Fatalf("goaccess ran %d times in total, want 1: the second call must skip it", runs)
	}
	if len(second.Pending) != 0 || len(second.Stats) != 1 || second.Stats[0].RequestsTotal != 1 || second.Stats[0].BytesTotal != 1000 {
		t.Fatalf("second call %+v, want the streamed stats", second)
	}
}
