package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"
)

// SECURITY: a migration import writes into the destination account's home
// as the account. Root never names a path in the home to a command
// (assertCopiedAsAccount, backup_restore_as_account_test.go).

func migrationImportFixture(t *testing.T) (src, home string, uid, gid int) {
	t.Helper()
	me := currentUsername(t)
	uid, gid = accountIDs(t, me)
	staging := t.TempDir()
	prevRoots := migrationStagingRoots
	migrationStagingRoots = []string{staging}
	home = t.TempDir()
	prevLookup := migrationLookupUser
	migrationLookupUser = func(string) (*user.User, error) {
		return &user.User{Uid: strconv.Itoa(uid), Gid: strconv.Itoa(gid), Username: "alice", HomeDir: home}, nil
	}
	t.Cleanup(func() { migrationStagingRoots, migrationLookupUser = prevRoots, prevLookup })
	// The chown pass gives the tree group www-data; the test user can only
	// chown to its own groups.
	asWWWData(t, gid)
	src = filepath.Join(staging, "job1", "extracted", "cp", "alice", "homedir")
	mustWrite(t, filepath.Join(src, "public_html", "index.php"), "<?php")
	mustWrite(t, filepath.Join(home, "public_html", "old.php"), "<?php")
	return src, home, uid, gid
}

func TestMigrationImportHome_CopiesAsTheAccount(t *testing.T) {
	for _, sub := range []string{"", "domains/a.test/public_html"} {
		src, home, uid, gid := migrationImportFixture(t)
		cmds := recordRestoreExec(t)
		raw, _ := json.Marshal(map[string]any{"job_id": "job1", "src_dir": src, "dest_user": "alice", "dest_subpath": sub})

		if _, err := migrationImportHomeHandler(context.Background(), raw); err != nil {
			t.Fatalf("subpath %q: %v", sub, err)
		}
		assertCopiedAsAccount(t, *cmds, home, filepath.Join(home, sub), uid, gid)
	}
}

// A real import through the account's receiving side: the files land, an
// interrupted file can resume (--append-verify), and the byte and file
// counts still come from rsync's summary.
func TestMigrationImportHome_RealCopy(t *testing.T) {
	realRsync(t)
	src, home, _, _ := migrationImportFixture(t)
	raw, _ := json.Marshal(map[string]any{"job_id": "job1", "src_dir": src, "dest_user": "alice"})

	res, err := migrationImportHomeHandler(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := drRead(t, filepath.Join(home, "public_html", "index.php")); got != "<?php" {
		t.Errorf("index.php = %q", got)
	}
	if got := drRead(t, filepath.Join(home, "public_html", "old.php")); got != "<?php" {
		t.Errorf("a home import keeps files the account already has: old.php = %q", got)
	}
	r := res.(migrationImportHomeResult)
	if r.Files != 1 || r.BytesCopied != int64(len("<?php")) {
		t.Errorf("result %+v, want 1 file of %d bytes", r, len("<?php"))
	}
	if fi, _ := os.Lstat(filepath.Join(home, "public_html", "index.php")); fi.Mode().Perm()&0o040 == 0 {
		t.Errorf("index.php %v, want group read", fi.Mode())
	}
}

func TestMigrationImportHome_HoldsStagedSourceOpen(t *testing.T) {
	realRsync(t)
	src, home, _, _ := migrationImportFixture(t)
	original := filepath.Join(filepath.Dir(src), "homedir-held")
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "SECRET"), "SECRET")
	prevHook := migrationImportBeforeCopy
	migrationImportBeforeCopy = func() {
		if err := os.Rename(src, original); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, src); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { migrationImportBeforeCopy = prevHook })
	raw, _ := json.Marshal(map[string]any{"job_id": "job1", "src_dir": src, "dest_user": "alice"})
	if _, err := migrationImportHomeHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if got := drRead(t, filepath.Join(home, "public_html", "index.php")); got != "<?php" {
		t.Errorf("original staged file = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(home, "SECRET")); err == nil {
		t.Error("replacement link content was copied into the home")
	}
}

// The import's group-read pass leaves a secret file owner-only.
func TestMigrationImportHome_SecretFileStaysOwnerOnly(t *testing.T) {
	realRsync(t)
	src, home, _, _ := migrationImportFixture(t)
	mustWrite(t, filepath.Join(src, "public_html", "wp-config.php"), "<?php define('DB_PASSWORD', 'x');")
	if err := os.Chmod(filepath.Join(src, "public_html", "wp-config.php"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"job_id": "job1", "src_dir": src, "dest_user": "alice"})

	if _, err := migrationImportHomeHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(home, "public_html", "wp-config.php")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("wp-config.php %v (%v), want 0600", fi.Mode(), err)
	}
	if fi, _ := os.Lstat(filepath.Join(home, "public_html", "index.php")); fi.Mode().Perm()&0o040 == 0 {
		t.Errorf("index.php %v, want group read", fi.Mode())
	}
}
