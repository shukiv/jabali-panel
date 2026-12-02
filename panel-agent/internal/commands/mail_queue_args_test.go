package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The admin Mail Queue's Retry and Delete sent `update QueuedMessage <id>
// nextRetry=<t>` and `delete QueuedMessage <id>`. stalwart-cli (1.0.14 and
// 2.0.1 alike) takes fields only through --field and ids only through --ids,
// and refused both with "unexpected argument", so neither action ever worked.

func stubQueueCLI(t *testing.T) func() []string {
	t.Helper()
	var argv []string
	origExec, origTok, origURL := execCommandContext, stalwartAdminTokenFunc, stalwartAdminURLFunc
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		argv = append([]string{name}, args...)
		return exec.CommandContext(ctx, "true")
	}
	stalwartAdminTokenFunc = func() (string, error) { return "tok", nil }
	stalwartAdminURLFunc = func() string { return "http://127.0.0.1:8446" }
	t.Cleanup(func() { execCommandContext, stalwartAdminTokenFunc, stalwartAdminURLFunc = origExec, origTok, origURL })
	return func() []string { return argv }
}

func TestMailQueueRetry_SetsNextRetryWithField(t *testing.T) {
	got := stubQueueCLI(t)
	params, _ := json.Marshal(map[string]string{"id": "343709671256752640"})
	if _, err := mailQueueRetryHandler(context.Background(), params); err != nil {
		t.Fatalf("retry: %v", err)
	}
	argv := strings.Join(got(), " ")
	want := regexp.MustCompile(`^stalwart-cli update QueuedMessage 343709671256752640 --field nextRetry=\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)
	if !want.MatchString(argv) {
		t.Errorf("retry argv = %q, want update <id> --field nextRetry=<RFC3339>", argv)
	}
}

func TestMailQueueDelete_PassesTheIDWithIds(t *testing.T) {
	got := stubQueueCLI(t)
	params, _ := json.Marshal(map[string]string{"id": "343709671256752640"})
	if _, err := mailQueueDeleteHandler(context.Background(), params); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if argv := strings.Join(got(), " "); argv != "stalwart-cli delete QueuedMessage --ids 343709671256752640" {
		t.Errorf("delete argv = %q, want delete QueuedMessage --ids <id>", argv)
	}
}
