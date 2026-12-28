package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func fakeWP(t *testing.T, script string) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}
	t.Cleanup(func() { execCommandContext = prev })
}

const wpEightMiB = "head -c 8388608 /dev/zero | tr '\\0' a"

func TestRunWPAsTenantOutRefusesOversizedOutput(t *testing.T) {
	fakeWP(t, wpEightMiB)
	out, err := runWPAsTenantOut(context.Background(), "tenant", "/site", "option", "get", "x")
	if err == nil || !strings.Contains(err.Error(), "wp output too large") {
		t.Fatalf("8 MiB of output: err = %v, want \"wp output too large\"", err)
	}
	if len(out) > 1024 {
		t.Fatalf("kept %d bytes of an oversized output", len(out))
	}
}

func TestRunWPAsTenantOutNormalOutputUnchanged(t *testing.T) {
	fakeWP(t, "printf '  hello\\n'; printf 'warn\\n' >&2")
	out, err := runWPAsTenantOut(context.Background(), "tenant", "/site", "option", "get", "x")
	if err != nil || out != "hello\nwarn" {
		t.Fatalf("out = %q, err = %v; want \"hello\\nwarn\", nil", out, err)
	}
}

func TestWordpressSearchReplaceRefusesOversizedOutput(t *testing.T) {
	fakeWP(t, wpEightMiB)
	raw := json.RawMessage(`{"os_user":"tenant","path":"/home/tenant/site","old_url":"https://a.example.com","new_url":"https://b.example.com"}`)
	_, err := wordpressSearchReplaceHandler(context.Background(), raw)
	if err == nil || !strings.Contains(err.Error(), "wp output too large") {
		t.Fatalf("err = %v, want \"wp output too large\"", err)
	}
	fakeWP(t, "printf 'done\\n'")
	got, err := wordpressSearchReplaceHandler(context.Background(), raw)
	if m, ok := got.(map[string]any); err != nil || !ok || m["output"] != "done" {
		t.Fatalf("normal run = %#v, %v", got, err)
	}
}

func TestUploadPathWPRefusesOversizedOutput(t *testing.T) {
	fakeWP(t, wpEightMiB)
	if _, err := uploadPathWP(context.Background(), "tenant", "option", "get", "upload_path"); err == nil || !strings.Contains(err.Error(), "wp output too large") {
		t.Fatalf("err = %v, want \"wp output too large\"", err)
	}
	fakeWP(t, "printf '\"\"\\n'")
	if out, err := uploadPathWP(context.Background(), "tenant", "option", "get", "upload_path"); err != nil || out != "\"\"\n" {
		t.Fatalf("normal run = %q, %v", out, err)
	}
	fakeWP(t, "printf 'boom\\n' >&2; exit 3")
	if _, err := uploadPathWP(context.Background(), "tenant", "option", "get", "upload_path"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("failure should carry stderr's last line, got %v", err)
	}
}
