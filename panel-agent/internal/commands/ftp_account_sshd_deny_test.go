package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// passwdWithAliases writes a passwd file with one tenant and the given
// panel-owned aliases (same uid, marked GECOS) and points the sync at it.
func passwdWithAliases(t *testing.T, aliases ...string) {
	t.Helper()
	lines := []string{"shop:x:1001:1001::/home/shop:/bin/bash"}
	for _, a := range aliases {
		lines = append(lines, a+":x:1001:1001:"+ftpAliasGecos+":/home/shop/site:/usr/sbin/nologin")
	}
	p := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := ftpSyncPasswdPath
	ftpSyncPasswdPath = p
	t.Cleanup(func() { ftpSyncPasswdPath = prev })
}

// denyExec records commands with the drop-in content at that moment. members
// maps alias -> already in the deny group; failSSHDT makes `sshd -t` fail.
func denyExec(t *testing.T, dropin string, members map[string]bool, failSSHDT bool) *[]string {
	t.Helper()
	var calls []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		line := strings.Join(append([]string{name}, args...), " ")
		body, _ := os.ReadFile(dropin)
		calls = append(calls, line+" | block:"+strings.Join(blockUsers(string(body)), ","))
		script := "exit 0"
		switch {
		case name == "id" && len(args) == 2 && args[0] == "-nG":
			if members[args[1]] {
				script = "echo " + args[1] + " " + denyGroupName
			} else {
				script = "echo " + args[1]
			}
		case name == "sshd" && failSSHDT:
			script = "exit 1"
		}
		return exec.CommandContext(ctx, "/bin/sh", "-c", script)
	}
	t.Cleanup(func() { execCommandContext = prev })
	return &calls
}

func blockUsers(conf string) []string {
	var out []string
	for _, l := range strings.Split(conf, "\n") {
		if u, ok := strings.CutPrefix(l, "Match User "); ok {
			out = append(out, u)
		}
	}
	return out
}

func syncParams(t *testing.T, names ...string) []byte {
	t.Helper()
	var accts []ftpSSHDSyncAccount
	for _, n := range names {
		accts = append(accts, ftpSSHDSyncAccount{Username: n, ChrootDir: "/home/shop", StartDir: "/"})
	}
	raw, _ := json.Marshal(ftpSSHDSyncParams{Accounts: accts})
	return raw
}

func has(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

// Mix: an enabled SFTP alias keeps its block; a disabled alias, an FTP-only
// alias and the alias of an ineligible owner have none (the panel renders no
// block for them) and so belong in the deny group.
func TestFtpSSHDSync_DenyGroupFollowsRenderedSet(t *testing.T) {
	path := xferEnv(t)
	passwdWithAliases(t, "shop_sftp", "shop_off", "shop_ftponly", "gone_alias")
	calls := denyExec(t, path, map[string]bool{"shop_sftp": true}, false)

	if _, err := ftpSSHDSyncHandler(context.Background(), syncParams(t, "shop_sftp")); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"shop_off", "shop_ftponly"} {
		if has(*calls, "usermod -aG "+denyGroupName+" "+a) < 0 {
			t.Errorf("%s must be in the deny group: %v", a, *calls)
		}
	}
	if has(*calls, "usermod -aG "+denyGroupName+" shop_sftp") >= 0 {
		t.Errorf("the rendered alias must not be added: %v", *calls)
	}
	if has(*calls, "gpasswd -d shop_sftp "+denyGroupName) < 0 {
		t.Errorf("the rendered alias must leave the deny group: %v", *calls)
	}
}

// Group before block removal; block before group removal.
func TestFtpSSHDSync_Ordering(t *testing.T) {
	path := xferEnv(t)
	passwdWithAliases(t, "shop_a", "shop_b")
	// Start: a has a block, b is held. Next sync: b gets a block, a loses its.
	if err := os.WriteFile(path, []byte(renderXferDropin([]ftpSSHDSyncAccount{{Username: "shop_a", ChrootDir: "/home/shop", StartDir: "/"}})), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := denyExec(t, path, map[string]bool{"shop_b": true}, false)
	if _, err := ftpSSHDSyncHandler(context.Background(), syncParams(t, "shop_b")); err != nil {
		t.Fatal(err)
	}
	add := has(*calls, "usermod -aG "+denyGroupName+" shop_a")
	if add < 0 || !strings.Contains((*calls)[add], "block:shop_a") {
		t.Fatalf("shop_a must join the deny group while its block still exists: %v", *calls)
	}
	rm := has(*calls, "gpasswd -d shop_b "+denyGroupName)
	if rm < 0 || !strings.Contains((*calls)[rm], "block:shop_b") {
		t.Fatalf("shop_b must leave the deny group only once its block is written: %v", *calls)
	}
}

func TestFtpSSHDSync_ValidationFailureKeepsDenies(t *testing.T) {
	path := xferEnv(t)
	t.Setenv("JABALI_SSHD_TEST_SKIP_VALIDATE", "")
	passwdWithAliases(t, "shop_a", "shop_b")
	old := renderXferDropin([]ftpSSHDSyncAccount{{Username: "shop_a", ChrootDir: "/home/shop", StartDir: "/"}})
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := denyExec(t, path, map[string]bool{"shop_b": true}, true)
	if _, err := ftpSSHDSyncHandler(context.Background(), syncParams(t, "shop_b")); err == nil {
		t.Fatal("sshd -t failure must fail the sync")
	}
	if got, _ := os.ReadFile(path); string(got) != old {
		t.Fatal("previous drop-in must be restored")
	}
	if has(*calls, "gpasswd -d shop_b") >= 0 {
		t.Fatalf("shop_b must stay denied after a failed sync: %v", *calls)
	}
	// A failed sync never takes a deny back: shop_a stays in the group.
	if has(*calls, "usermod -aG "+denyGroupName+" shop_a") < 0 || has(*calls, "gpasswd -d shop_a") >= 0 {
		t.Fatalf("shop_a must be added and stay denied after a failed sync: %v", *calls)
	}
}

func TestFtpLockTenant_AddsEveryAliasToDenyGroup(t *testing.T) {
	passwdWithAliases(t, "shop_a", "shop_b")
	prev := ftpUserLookup
	ftpUserLookup = func(name string) (*user.User, error) {
		return &user.User{Username: name, Uid: "1001", Gid: "1001", HomeDir: "/home/" + name}, nil
	}
	t.Cleanup(func() { ftpUserLookup = prev })
	calls := denyExec(t, filepath.Join(t.TempDir(), "none"), nil, false)
	if _, err := ftpAccountLockTenantHandler(context.Background(), []byte(`{"tenant_username":"shop"}`)); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"shop_a", "shop_b"} {
		add, lock := has(*calls, "usermod -aG "+denyGroupName+" "+a), has(*calls, "usermod -L "+a)
		if add < 0 || lock < 0 || add > lock {
			t.Errorf("%s: deny group (%d) must come before usermod -L (%d): %v", a, add, lock, *calls)
		}
	}
}

func TestFtpSSHDSync_UnreadablePasswdFailsBeforeWriting(t *testing.T) {
	path := xferEnv(t)
	prev := ftpSyncPasswdPath
	ftpSyncPasswdPath = filepath.Join(t.TempDir(), "absent-passwd")
	t.Cleanup(func() { ftpSyncPasswdPath = prev })
	denyExec(t, path, nil, false)
	_, err := ftpSSHDSyncHandler(context.Background(), syncParams(t, "shop_a"))
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != agentwire.CodeInternal {
		t.Fatalf("got %v, want an internal AgentError", err)
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Fatal("the drop-in must not be written when passwd cannot be read")
	}
}

func TestRenderSftpDropin_ClosesStreamLocalForwarding(t *testing.T) {
	for _, pw := range []bool{false, true} {
		out := renderSftpDropin(pw)
		if !strings.Contains(out, "\n    AllowStreamLocalForwarding no\n") {
			t.Fatalf("managed sftp drop-in lacks AllowStreamLocalForwarding no (pw=%v)", pw)
		}
	}
	if !strings.Contains(renderSftpDropin(true), "PasswordAuthentication yes") {
		t.Fatal("password setting must still follow Server Settings")
	}
}
