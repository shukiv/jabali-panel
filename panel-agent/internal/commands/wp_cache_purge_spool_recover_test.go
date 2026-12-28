package commands

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestWpPurgeTickRecoversFromPanic(t *testing.T) {
	origDir, origCollect := wpPurgeSpoolDir, collectWpPurgeFile
	wpPurgeSpoolDir = t.TempDir()
	t.Cleanup(func() { wpPurgeSpoolDir = origDir; collectWpPurgeFile = origCollect })
	if err := os.WriteFile(filepath.Join(wpPurgeSpoolDir, "a.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	collectWpPurgeFile = func(_ string, _ *slog.Logger) *wpPurgeItem {
		calls++
		if calls == 1 {
			panic("boom")
		}
		return nil
	}
	ctx, log := context.Background(), slog.Default()
	runWpPurgeTickRecover(ctx, log) // must not panic
	runWpPurgeTickRecover(ctx, log)
	if calls != 2 {
		t.Fatalf("calls=%d, want 2: the tick after a panic did not run", calls)
	}
}
