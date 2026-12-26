package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// Every agent door that runs useradd for a hosting account holds the same
// name rules as user.create: no reserved server name, no name that is already
// a group. The fake host answers getent from groups (name -> gid), reports no
// account as existing, and records every command.
func doorExec(t *testing.T, groups map[string]string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		calls = append(calls, name+" "+strings.Join(args, " "))
		mu.Unlock()
		switch {
		case name == "id":
			return exec.CommandContext(ctx, "false")
		case name == "getent" && len(args) == 2 && args[0] == "group":
			if gid, ok := groups[args[1]]; ok {
				return exec.CommandContext(ctx, "echo", args[1]+":x:"+gid+":")
			}
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

func useraddCalls(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "useradd ") {
			out = append(out, c)
		}
	}
	return out
}

func setUIDMin(t *testing.T, min string) {
	t.Helper()
	defs := filepath.Join(t.TempDir(), "login.defs")
	if err := os.WriteFile(defs, []byte("UID_MIN "+min+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := loginDefsPath
	loginDefsPath = defs
	t.Cleanup(func() { loginDefsPath = prev })
}

const doorNormalName = "zqdoortenant"

func TestEnsureLinuxUser_NameRules(t *testing.T) {
	cases := []struct {
		name   string
		user   string
		groups map[string]string
		want   bool // useradd runs
	}{
		{"reserved", "jabalix", nil, false},
		{"reserved list", "docker", nil, false},
		{"existing group", doorNormalName, map[string]string{doorNormalName: "900"}, false},
		{"normal", doorNormalName, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := doorExec(t, c.groups)
			err := ensureLinuxUser(context.Background(), c.user)
			ran := len(useraddCalls(calls())) > 0
			if ran != c.want || (err == nil) != c.want {
				t.Fatalf("useradd ran=%v err=%v, want ran=%v", ran, err, c.want)
			}
		})
	}
}

func restoreWarnings(t *testing.T, name string, mu backup.ManifestUser) []string {
	t.Helper()
	_, warnings := applyAccountRestore(context.Background(), t.TempDir(), name, mu, nil, nil, restoreEnforcement{})
	return warnings
}

func TestApplyAccountRestore_NameRules(t *testing.T) {
	cases := []struct {
		name   string
		user   string
		groups map[string]string
		want   bool
	}{
		{"reserved", "jabalix", nil, false},
		{"existing group", doorNormalName, map[string]string{doorNormalName: "900"}, false},
		{"normal", doorNormalName, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setUIDMin(t, "1000")
			calls := doorExec(t, c.groups)
			warnings := restoreWarnings(t, c.user, backup.ManifestUser{Username: c.user})
			ran := len(useraddCalls(calls())) > 0
			if ran != c.want {
				t.Fatalf("useradd ran=%v, want %v (warnings %v)", ran, c.want, warnings)
			}
			if !c.want && !strings.Contains(strings.Join(warnings, "|"), "apply skipped") {
				t.Fatalf("refusal not reported as apply skipped: %v", warnings)
			}
		})
	}
}

func TestApplyAccountRestore_ManifestUIDOutsideHostRangeIsNotUsed(t *testing.T) {
	cases := []struct {
		name    string
		uid     uint32
		wantUID bool
	}{
		{"below UID_MIN", 999, false},
		{"nobody", 65534, false},
		{"above limit", 70000, false},
		{"at UID_MIN", 1000, true},
		{"ordinary", 1500, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setUIDMin(t, "1000")
			calls := doorExec(t, nil)
			warnings := restoreWarnings(t, doorNormalName, backup.ManifestUser{Username: doorNormalName, UIDAtSource: c.uid})
			adds := useraddCalls(calls())
			if len(adds) != 1 {
				t.Fatalf("useradd calls = %v", adds)
			}
			if has := strings.Contains(adds[0], "--uid"); has != c.wantUID {
				t.Fatalf("--uid present=%v, want %v: %s", has, c.wantUID, adds[0])
			}
			warned := strings.Contains(strings.Join(warnings, "|"), "source uid")
			if warned == c.wantUID {
				t.Fatalf("source-uid warning=%v for uid %d: %v", warned, c.uid, warnings)
			}
		})
	}
}

func osUsersStage(t *testing.T, name string, uid int) string {
	t.Helper()
	b, _ := json.Marshal(osUsersBundle{
		Passwd: []string{name + ":x:" + itoa(uid) + ":" + itoa(uid) + "::/home/" + name + ":/bin/bash"},
		Group:  []string{name + ":x:" + itoa(uid) + ":"},
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "os_users.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestApplyOSUsersMerge_TenantNameRules(t *testing.T) {
	cases := []struct {
		name   string
		user   string
		groups map[string]string
		want   bool
	}{
		{"reserved", "jabalix", nil, false},
		{"group of another gid", doorNormalName, map[string]string{doorNormalName: "900"}, false},
		{"own group of the same gid", doorNormalName, map[string]string{doorNormalName: "1500"}, true},
		{"normal", doorNormalName, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setUIDMin(t, "1000")
			calls := doorExec(t, c.groups)
			applyOSUsersMerge(context.Background(), osUsersStage(t, c.user, 1500))
			if ran := len(useraddCalls(calls())) > 0; ran != c.want {
				t.Fatalf("useradd ran=%v, want %v", ran, c.want)
			}
		})
	}
}

// The full-server restore also carries the panel's own service accounts
// (system uid, primary group of the panel): those are restored on purpose.
func TestApplyOSUsersMerge_ServiceAccountsStillRestored(t *testing.T) {
	setUIDMin(t, "1000")
	calls := doorExec(t, nil)
	b, _ := json.Marshal(osUsersBundle{
		Passwd: []string{"jabali-mail:x:990:990::/var/lib/jabali-mail:/usr/sbin/nologin"},
		Group:  []string{"jabali-mail:x:990:"},
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "os_users.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	applyOSUsersMerge(context.Background(), dir)
	if len(useraddCalls(calls())) != 1 {
		t.Fatalf("service account not restored: %v", calls())
	}
}
