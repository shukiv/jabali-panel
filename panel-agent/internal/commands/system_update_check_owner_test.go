package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/panelrepo"
)

func withCheckoutOwner(t *testing.T, uid uint32) {
	t.Helper()
	prev := panelrepo.OwnerUID
	panelrepo.OwnerUID = func(string) (uint32, error) { return uid, nil }
	t.Cleanup(func() { panelrepo.OwnerUID = prev })
}

func TestSystemUpdateCheck_ChannelTagTarget(t *testing.T) {
	tests := []struct {
		name      string
		channel   string
		tagExists bool
		want      string
	}{
		{name: "development tag", channel: "development", tagExists: true, want: "refs/tags/development"},
		{name: "development without tag", channel: "development", want: "HEAD"},
		{name: "stable tag", channel: "stable", tagExists: true, want: "refs/tags/stable"},
		{name: "stable without tag", channel: "stable", want: "HEAD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withCheckoutOwner(t, 0)
			var calls [][]string
			prev := execCommandContext
			execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				calls = append(calls, append([]string{name}, args...))
				joined := strings.Join(args, " ")
				if strings.Contains(joined, "refs/tags/") && strings.Contains(joined, "^{commit}") && !tt.tagExists {
					return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 1")
				}
				return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
			}
			t.Cleanup(func() { execCommandContext = prev })

			payload, _ := json.Marshal(systemUpdateCheckParams{Channel: tt.channel})
			if _, err := systemUpdateCheckHandler(context.Background(), payload); err != nil {
				t.Fatalf("update check: %v", err)
			}
			var got string
			for _, call := range calls {
				if len(call) >= 2 && call[len(call)-2] == "--count" {
					got = strings.TrimPrefix(call[len(call)-1], "HEAD..")
				}
			}
			if got != tt.want {
				t.Errorf("update target = %q, want %q; calls=%v", got, tt.want, calls)
			}
		})
	}
}

// GH #2467: since #2399 the checkout is root-owned, and git refuses it to the
// service user ("detected dubious ownership"). The check must run git as
// root there, with system and global config off, never through sudo.
func TestSystemUpdateCheck_RootOwnedCheckoutRunsGitAsRoot(t *testing.T) {
	withCheckoutOwner(t, 0)
	calls := recordExec(t)
	if _, err := systemUpdateCheckHandler(context.Background(), json.RawMessage(`{"channel":"stable"}`)); err != nil {
		t.Fatalf("update check: %v", err)
	}
	if len(*calls) == 0 {
		t.Fatal("the check ran no git command")
	}
	for _, c := range *calls {
		if len(c) < 6 || c[0] != "env" || c[1] != "GIT_CONFIG_NOSYSTEM=1" || c[2] != "GIT_CONFIG_GLOBAL=/dev/null" ||
			c[3] != "git" || c[4] != "-C" || c[5] != systemRepoDir {
			t.Errorf("git not run as root on a root-owned checkout: %q", c)
		}
	}
	first := (*calls)[0]
	if got := first[len(first)-2:]; got[0] != "rev-parse" || got[1] != "HEAD" {
		t.Errorf("first call = %q, want it to read HEAD", first)
	}
}

// A checkout from before #2399 is still the service user's: git runs as that
// user, as before.
func TestSystemUpdateCheck_ServiceUserCheckoutRunsGitAsServiceUser(t *testing.T) {
	withCheckoutOwner(t, 1000)
	calls := recordExec(t)
	if _, err := systemUpdateCheckHandler(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("update check: %v", err)
	}
	if len(*calls) == 0 {
		t.Fatal("the check ran no git command")
	}
	for _, c := range *calls {
		if len(c) < 7 || c[0] != "sudo" || c[1] != "-u" || c[2] != systemServiceUser || c[3] != "-H" || c[4] != "git" {
			t.Errorf("git not run as the service user on its own checkout: %q", c)
		}
	}
}
