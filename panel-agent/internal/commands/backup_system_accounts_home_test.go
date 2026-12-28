package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A system restore with include_accounts copies each account's home as the
// account, the same as an account restore.

func TestSystemRestoreAccountHome_CopiedAsTheAccount(t *testing.T) {
	me := currentUsername(t)
	uid, gid := accountIDs(t, me)
	home := filepath.Join(homesFixture(t), me)
	src := filepath.Join(t.TempDir(), "home", "home", me)
	mustWrite(t, filepath.Join(home, "index.html"), "live")
	mustWrite(t, filepath.Join(src, "index.html"), "from the backup")
	cmds := recordRestoreExec(t)

	line, warnings := restoreSystemAccountHome(context.Background(), me, src)

	assertCopiedAsAccount(t, *cmds, home, home, uid, gid)
	if line != "home: "+me+" -> /home/"+me || len(warnings) != 0 {
		t.Errorf("applied %q, warnings %v", line, warnings)
	}
}

// An account with no home yet gets one, the account's, for the copy to land in.
func TestSystemRestoreAccountHome_MissingHomeIsCreatedForTheAccount(t *testing.T) {
	me := currentUsername(t)
	uid, gid := accountIDs(t, me)
	home := filepath.Join(homesFixture(t), me)
	src := filepath.Join(t.TempDir(), "home", "home", me)
	mustWrite(t, filepath.Join(src, "index.html"), "from the backup")
	cmds := recordRestoreExec(t)

	_, warnings := restoreSystemAccountHome(context.Background(), me, src)

	assertCopiedAsAccount(t, *cmds, home, home, uid, gid)
	fi, err := os.Lstat(home)
	if err != nil || !fi.IsDir() {
		t.Fatalf("home not created: %v (warnings %v)", err, warnings)
	}
	if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid {
		t.Errorf("home owner %d, want %d", st.Uid, uid)
	}
}

// A copy stopped on the disk quota says so and is not reported as applied.
func TestSystemRestoreAccountHome_StoppedOnTheQuota(t *testing.T) {
	me := currentUsername(t)
	home := filepath.Join(homesFixture(t), me)
	src := filepath.Join(t.TempDir(), "home", "home", me)
	mustWrite(t, filepath.Join(home, "index.html"), "live")
	mustWrite(t, filepath.Join(src, "index.html"), "from the backup")
	stopRsync(t, quotaOut, 23)

	line, warnings := restoreSystemAccountHome(context.Background(), me, src)

	if line != "" {
		t.Errorf("applied %q for a copy that stopped", line)
	}
	if strings.Join(warnings, "\n") != "user="+me+" home: "+restoreQuotaStop {
		t.Errorf("warnings %q, want the quota message", warnings)
	}
}
