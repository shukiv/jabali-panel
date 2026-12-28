package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func importRunArgs(t *testing.T, params string) []string {
	t.Helper()
	var systemdRun []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemd-run" {
			systemdRun = args
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	if _, err := migrationImportRunHandler(context.Background(), json.RawMessage(params)); err != nil {
		t.Fatalf("handler: %v", err)
	}
	return systemdRun
}

// The adopt confirmation reaches `jabali migrate import` only as the fixed
// flag, and only when the request set it.
func TestMigrationImportRun_AdoptFlag(t *testing.T) {
	const job = `"job_id":"01KYNJ4TMHTYQH133SKARBZ4R2","target_user":"acct"`
	if args := importRunArgs(t, `{`+job+`,"adopt_existing_user":true}`); !slices.Contains(args, "--adopt-existing-user") {
		t.Fatalf("flag missing: %v", args)
	}
	if args := importRunArgs(t, `{`+job+`}`); strings.Contains(strings.Join(args, " "), "adopt") {
		t.Fatalf("flag present without the request asking: %v", args)
	}
}
