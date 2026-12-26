package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// renameExec fakes the host for user.rename: users lists the existing
// accounts (name -> uid), groups the existing group names. It records every
// command so a test can prove nothing was renamed.
func renameExec(t *testing.T, users map[string]string, groups []string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		calls = append(calls, name+" "+strings.Join(args, " "))
		mu.Unlock()
		switch {
		case name == "id" && len(args) == 2 && args[0] == "-u":
			if uid, ok := users[args[1]]; ok {
				return exec.CommandContext(ctx, "echo", uid)
			}
		case name == "id" && len(args) == 1:
			if _, ok := users[args[0]]; ok {
				return exec.CommandContext(ctx, "true")
			}
		case name == "getent" && len(args) == 2 && args[0] == "group":
			for _, g := range groups {
				if g == args[1] {
					return exec.CommandContext(ctx, "echo", g+":x:900:")
				}
			}
		default:
			return exec.CommandContext(ctx, "true")
		}
		return exec.CommandContext(ctx, "false")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

func renameParams(oldU, newU string, uid int) json.RawMessage {
	b, _ := json.Marshal(userRenameParams{OldUsername: oldU, NewUsername: newU, UID: uid})
	return b
}

func assertNothingRenamed(t *testing.T, calls []string) {
	t.Helper()
	for _, c := range calls {
		for _, bad := range []string{"usermod", "groupmod", "pkill", "loginctl"} {
			if strings.HasPrefix(c, bad) {
				t.Fatalf("host was changed: %q", c)
			}
		}
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != code {
		t.Fatalf("err = %v, want code %v", err, code)
	}
}

func TestUserRename_RefusesReservedName(t *testing.T) {
	for _, name := range []string{"pma", "docker"} {
		t.Run(name, func(t *testing.T) {
			calls := renameExec(t, map[string]string{"alice": "1001"}, nil)
			_, err := userRenameHandler(context.Background(), renameParams("alice", name, 1001))
			wantCode(t, err, agentwire.CodeInvalidArgument)
			assertNothingRenamed(t, calls())
		})
	}
}

func TestUserRename_RefusesNameOfExistingGroup(t *testing.T) {
	calls := renameExec(t, map[string]string{"alice": "1001"}, []string{"sharedgrp"})
	_, err := userRenameHandler(context.Background(), renameParams("alice", "sharedgrp", 1001))
	wantCode(t, err, agentwire.CodeInvalidArgument)
	assertNothingRenamed(t, calls())
}

// A finished rename may be retried, but a name held by a different account
// (other uid) is not "already done".
func TestUserRename_AlreadyDoneOnlyForSameAccount(t *testing.T) {
	renameExec(t, map[string]string{"bob": "1001"}, []string{"bob"})
	res, err := userRenameHandler(context.Background(), renameParams("alice", "bob", 1001))
	if err != nil || !res.(userRenameResponse).AlreadyDone {
		t.Fatalf("same uid: res=%v err=%v, want AlreadyDone", res, err)
	}

	renameExec(t, map[string]string{"bob": "2002"}, []string{"bob"})
	_, err = userRenameHandler(context.Background(), renameParams("alice", "bob", 1001))
	wantCode(t, err, agentwire.CodeAlreadyExists)
}
