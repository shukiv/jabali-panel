package commands

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func certLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// noLineageCrash leaves what an install that died after writing the new pair
// leaves: the record of the previous files (nil = there was none) in the aside
// dir and the new pair in live/<d>, plus an unrelated file in live/<d>.
func noLineageCrash(t *testing.T, root, d string, prevCert, prevKey []byte, newCert, newKey string) string {
	t.Helper()
	if _, err := writeNoLineageRecord(root, d, prevCert, prevCert != nil, prevKey, prevKey != nil); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(root, "live", d)
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]string{"fullchain.pem": newCert, "privkey.pem": newKey, "README": "keep me"} {
		if err := os.WriteFile(filepath.Join(live, name), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return live
}

func TestRecoverSweep_NoLineage_PreviousPairRestored(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, c, k := genPair(t, kindEC, d)
	live := noLineageCrash(t, root, d, []byte("old cert\n"), []byte("old key\n"), c, k)
	RecoverCustomCertInstalls(context.Background(), certLog())
	for name, want := range map[string]struct {
		body string
		mode os.FileMode
	}{"fullchain.pem": {"old cert\n", 0o644}, "privkey.pem": {"old key\n", 0o600}} {
		b, err := os.ReadFile(filepath.Join(live, name))
		fi, _ := os.Stat(filepath.Join(live, name))
		if err != nil || string(b) != want.body || fi.Mode().Perm() != want.mode {
			t.Errorf("%s: got %q mode %v err %v", name, b, fi.Mode().Perm(), err)
		}
	}
	noBackupDirs(t, root)
}

func TestRecoverSweep_NoLineage_NoPreviousPair_NewFilesRemoved(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, c, k := genPair(t, kindEC, d)
	live := noLineageCrash(t, root, d, nil, nil, c, k)
	RecoverCustomCertInstalls(context.Background(), certLog())
	for _, f := range []string{"fullchain.pem", "privkey.pem"} {
		if _, err := os.Lstat(filepath.Join(live, f)); !os.IsNotExist(err) {
			t.Errorf("%s left behind (%v)", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(live, "README")); err != nil {
		t.Errorf("unrelated file lost: %v", err)
	}
	noBackupDirs(t, root)
}

func TestRecoverSweep_NoLineage_AcceptedPairKept(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, c, k := genPair(t, kindEC, d)
	live := noLineageCrash(t, root, d, []byte("old cert\n"), []byte("old key\n"), c, k)
	RecoverCustomCertInstalls(context.Background(), certLog())
	if b, _ := os.ReadFile(filepath.Join(live, "fullchain.pem")); string(b) != c {
		t.Error("accepted pair not kept")
	}
	noBackupDirs(t, root)
}

func TestRecoverSweep_Lineage_AcceptedPairKept(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, c, k := genPair(t, kindEC, d)
	crashFixture(t, root, d, c, k)
	RecoverCustomCertInstalls(context.Background(), certLog())
	if b, _ := os.ReadFile(filepath.Join(root, "live", d, "fullchain.pem")); string(b) != c {
		t.Error("accepted pair not kept")
	}
	noBackupDirs(t, root)
}

func TestRecoverSweep_Lineage_RenamedBack(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, c, k := genPair(t, kindEC, d)
	crashFixture(t, root, d, c, k)
	RecoverCustomCertInstalls(context.Background(), certLog())
	if _, err := os.Readlink(filepath.Join(root, "live", d, "fullchain.pem")); err != nil {
		t.Errorf("lineage not back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "renewal", d+".conf")); err != nil {
		t.Errorf("renewal conf not back: %v", err)
	}
	noBackupDirs(t, root)
}

func TestRecoverLeftover_PrivkeySymlink_NotKept(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	_, c, k := genPair(t, kindEC, d)
	live := noLineageCrash(t, root, d, []byte("old cert\n"), []byte("old key\n"), c, k)
	target := filepath.Join(root, "elsewhere.pem")
	if err := os.Rename(filepath.Join(live, "privkey.pem"), target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(live, "privkey.pem")); err != nil {
		t.Fatal(err)
	}
	if err := recoverLeftoverLineage(context.Background(), root, d); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(live, "privkey.pem"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("privkey.pem still a link or missing (%v)", err)
	}
	if b, _ := os.ReadFile(filepath.Join(live, "privkey.pem")); string(b) != "old key\n" {
		t.Errorf("previous key not restored: %q", b)
	}
	noBackupDirs(t, root)
}

func TestRecoverSweep_BadNameAndSymlinkLeftAlone(t *testing.T) {
	ok, reloads := false, 0
	root := installFixture(t, &ok, &reloads)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(root, ".jabali-custom-bad_name")
	if err := os.Mkdir(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, ".jabali-custom-b.example.com")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	RecoverCustomCertInstalls(context.Background(), certLog())
	if _, err := os.Lstat(bad); err != nil {
		t.Errorf("bad-name entry touched: %v", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink entry touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("outside target touched: %v", err)
	}
}

func TestSSLInstallCustom_RecordWriteFails_NothingChanged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	const d = "a.example.com"
	live := filepath.Join(root, "live", d)
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "fullchain.pem"), []byte("old cert\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "privkey.pem"), []byte("old key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	_, c, k := genPair(t, kindEC, d)
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, d, c, k)); err == nil {
		t.Fatal("handler succeeded though the record could not be written")
	}
	if b, _ := os.ReadFile(filepath.Join(live, "fullchain.pem")); string(b) != "old cert\n" {
		t.Errorf("live cert changed: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(live, "privkey.pem")); string(b) != "old key\n" {
		t.Errorf("live key changed: %q", b)
	}
	if reloads != 0 {
		t.Errorf("reloaded %d times", reloads)
	}
}

func TestSSLInstallCustom_NoLineage_RecordGoneAfterInstall(t *testing.T) {
	ok, reloads := true, 0
	root := installFixture(t, &ok, &reloads)
	_, c, k := genPair(t, kindEC, "a.example.com")
	if _, err := sslInstallCustomHandler(context.Background(), installParams(t, "a.example.com", c, k)); err != nil {
		t.Fatal(err)
	}
	noBackupDirs(t, root)
}
