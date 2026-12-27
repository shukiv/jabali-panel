package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SECURITY: the local side of a migration pull writes as the destination
// account, and root's passes over the pulled tree go by file descriptor,
// never by path.

// pullFixture sets up a pull into alice's home (the test user's ids) and
// returns its request and where it lands.
func pullFixture(t *testing.T) (raw []byte, home, dest string) {
	t.Helper()
	uid, gid := accountIDs(t, currentUsername(t))
	www := gid // stands in for www-data: the test user can chown only to its own groups
	homes := homesFixture(t)
	prevHomes := homesRoot
	homesRoot = homes // the handler binds dest_path to tenantHomeDir(dest_user)
	t.Cleanup(func() { homesRoot = prevHomes })
	home = filepath.Join(homes, "alice")
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatal(err)
	}
	secrets := t.TempDir()
	prevSecrets := migrationSecretsDir
	migrationSecretsDir = secrets
	t.Cleanup(func() { migrationSecretsDir = prevSecrets })
	const job = "01JABCDEFGHJKMNPQRSTVWXYZ0"
	mustWrite(t, filepath.Join(secrets, job+".env"), "SSH_PASSWORD=pw\n")
	prevExec := execCommand
	execCommand = func(name string, args ...string) *exec.Cmd {
		line := name + " " + strings.Join(args, " ")
		switch line {
		case "getent passwd alice":
			return exec.Command("echo", fmt.Sprintf("alice:x:%d:%d::%s:/bin/sh", uid, gid, home))
		case "getent group www-data":
			return exec.Command("echo", fmt.Sprintf("www-data:x:%d:", www))
		}
		return exec.Command("false")
	}
	t.Cleanup(func() { execCommand = prevExec })
	dest = filepath.Join(home, "domains", "a.test", "public_html")
	raw, _ = json.Marshal(map[string]any{
		"job_id": job, "host": "src.example.com", "ssh_user": "srcuser",
		"secret_path": filepath.Join(secrets, job+".env"),
		"src_account": "srcuser", "src_path": "/home/srcuser/public_html",
		"dest_path": dest, "dest_user": "alice",
	})
	return raw, home, dest
}

func TestRsyncRemoteHome_PullsAsTheAccount(t *testing.T) {
	uid, gid := accountIDs(t, currentUsername(t))
	raw, home, dest := pullFixture(t)
	cmds := recordRestoreExec(t)

	if _, err := migrationRsyncRemoteHomeHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	pulled := false
	for _, c := range *cmds {
		if strings.Contains(c, " rsync ") && strings.HasSuffix(c, " "+dest+"/") {
			if !strings.Contains(c, fmt.Sprintf(" --copy-as=%d:%d ", uid, gid)) {
				t.Errorf("the pull does not write as the account %d:%d: %q", uid, gid, c)
			}
			if !strings.Contains(c, " --timeout=600 ") {
				t.Errorf("the pull has no --timeout=600: %q", c)
			}
			pulled = true
			continue
		}
		for _, a := range strings.Fields(c)[1:] {
			if inTree(a, home) {
				t.Errorf("root ran %q on a path in the home", c)
				break
			}
		}
	}
	if !pulled {
		t.Errorf("no pull into %s; ran %q", dest, *cmds)
	}
}
