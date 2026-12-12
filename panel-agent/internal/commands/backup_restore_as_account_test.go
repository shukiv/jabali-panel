package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// SECURITY: a restore or a migration copies into a live account's home, which
// the account owns and can change during the copy. The copy's receiving
// side runs as the account, and root never names a path in the home to a
// command: root's own passes over the home walk it by file descriptor.

func accountIDs(t *testing.T, name string) (uid, gid int) {
	t.Helper()
	u, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return uid, gid
}

func inTree(path, root string) bool {
	path, root = strings.TrimSuffix(path, "/"), filepath.Clean(root)
	return path == root || strings.HasPrefix(path, root+"/")
}

// assertCopiedAsAccount checks that cmds hold an rsync into dir, in home,
// whose receiving side is the account uid:gid, and that no other command
// names a path in the home.
func assertCopiedAsAccount(t *testing.T, cmds []string, home, dir string, uid, gid int) {
	t.Helper()
	copied := false
	for _, c := range cmds {
		f := strings.Fields(c)
		if f[0] == "rsync" && strings.HasSuffix(c, " env:"+strings.TrimSuffix(dir, "/")+"/") {
			if !strings.Contains(c, " --rsh=env ") || !strings.Contains(c, fmt.Sprintf(" --remote-option=--copy-as=%d:%d ", uid, gid)) {
				t.Errorf("copy into %s does not receive as the account %d:%d: %q", dir, uid, gid, c)
			}
			copied = true
			continue
		}
		for _, a := range f[1:] {
			if inTree(a, home) {
				t.Errorf("root ran %q on a path in the home", c)
				break
			}
		}
	}
	if !copied {
		t.Errorf("no copy into %s by the account; ran %q", dir, cmds)
	}
}

func homesFixture(t *testing.T) (homes string) {
	t.Helper()
	homes = t.TempDir()
	prev := restoreHomeRoot
	restoreHomeRoot = homes
	t.Cleanup(func() { restoreHomeRoot = prev })
	return homes
}

func TestAccountRestore_HomeIsCopiedAsTheAccount(t *testing.T) {
	me := currentUsername(t)
	uid, gid := accountIDs(t, me)
	home := filepath.Join(homesFixture(t), me)
	root := t.TempDir()
	mustWrite(t, filepath.Join(home, "index.html"), "live")
	mustWrite(t, filepath.Join(root, "home", "home", me, "index.html"), "from the backup")
	cmds := recordRestoreExec(t)
	stages := []backup.ManifestStage{{Name: backup.StageHome}}
	results := []backupRestoreStage{{Name: backup.StageHome, Status: backup.StageStatusOK}}

	_, warnings := applyAccountRestore(context.Background(), root, me, backup.ManifestUser{Username: me}, stages, results, restoreEnforcement{})

	assertCopiedAsAccount(t, *cmds, home, home, uid, gid)
	if hasWarning(warnings, "home:") {
		t.Errorf("warnings %v", warnings)
	}
}

// A restore whose account has no home yet (useradd --no-create-home) gets
// one, the account's, for the copy to land in.
func TestAccountRestore_MissingHomeIsCreatedForTheAccount(t *testing.T) {
	me := currentUsername(t)
	uid, gid := accountIDs(t, me)
	home := filepath.Join(homesFixture(t), me)
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "home", "home", me, "index.html"), "from the backup")
	cmds := recordRestoreExec(t)
	stages := []backup.ManifestStage{{Name: backup.StageHome}}
	results := []backupRestoreStage{{Name: backup.StageHome, Status: backup.StageStatusOK}}

	_, warnings := applyAccountRestore(context.Background(), root, me, backup.ManifestUser{Username: me}, stages, results, restoreEnforcement{})

	assertCopiedAsAccount(t, *cmds, home, home, uid, gid)
	if fi, err := os.Lstat(home); err != nil || !fi.IsDir() {
		t.Errorf("home not created: %v (warnings %v)", err, warnings)
	}
}

type noRestic struct{}

func (noRestic) Run(context.Context, string, []string, []string, io.Reader) ([]byte, []byte, error) {
	return nil, nil, nil
}

func TestSelectiveRestore_HomeIsCopiedAsTheAccount(t *testing.T) {
	me := currentUsername(t)
	uid, gid := accountIDs(t, me)
	home := filepath.Join(homesFixture(t), me)
	staging := t.TempDir()
	mustWrite(t, filepath.Join(home, "index.html"), "live")
	mustWrite(t, filepath.Join(staging, "home", "home", me, "index.html"), "from the backup")
	cmds := recordRestoreExec(t)
	c := backup.New(backup.ResticConfig{Repo: "repo", PasswordFile: "pw", Runner: noRestic{}})

	if warn := applySelectiveHome(context.Background(), staging, me, &backup.ManifestStage{SnapshotID: "s1"}, c); warn != "" {
		t.Errorf("warning %q", warn)
	}
	assertCopiedAsAccount(t, *cmds, home, home, uid, gid)
}

func TestRestoreDomainFiles_CopiesAsTheAccount(t *testing.T) {
	me := currentUsername(t)
	uid, gid := accountIDs(t, me)
	home := filepath.Join(homesFixture(t), me)
	if err := os.Mkdir(home, 0o750); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "staged") + "/"
	mustWrite(t, filepath.Join(src, "index.php"), "backup")
	cmds := recordRestoreExec(t)

	for _, deleteExtra := range []bool{false, true} {
		*cmds = nil
		if err := restoreDomainFiles(context.Background(), src, home, "example.com", uid, gid, deleteExtra); err != nil {
			t.Fatal(err)
		}
		assertCopiedAsAccount(t, *cmds, home, filepath.Join(home, "domains", "example.com"), uid, gid)
	}
}
