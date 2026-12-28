package commands

import (
	"context"
	"os/exec"
	"testing"
)

// fakeCurlSh makes execCommandContext run a shell snippet in place of curl.
func fakeCurlSh(t *testing.T, script string) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func TestCurlCapped_NonZeroExitIsNoBody(t *testing.T) {
	fakeCurlSh(t, `head -c 1024 /dev/zero | tr '\0' x; exit 63`)
	if got := curlCapped(context.Background(), warmupMaxBody, nil); got != "" {
		t.Fatalf("curl exit 63 with 1 KiB written: got %d bytes, want \"\"", len(got))
	}
}

func TestCurlCapped_ZeroExitKeepsBody(t *testing.T) {
	fakeCurlSh(t, `printf 200`)
	if got := curlCapped(context.Background(), warmupStatusMax, nil); got != "200" {
		t.Fatalf("got %q, want 200", got)
	}
}
