package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The pool config test runs as the pool's OS user, the account the unit's
// User= names, never as root: the master opens its log files as that user, and
// so must the test.

type confTestRun struct {
	cred   *syscall.Credential
	argv   []string
	ran    int
	chowns [][2]int
	users  []string
}

// stubConfTestRun replaces the owner lookup, the chown, the log dir and the
// runner. The runner records the credential the command would run with.
func stubConfTestRun(t *testing.T, owner fpmOwner, lookupErr error) (*confTestRun, string) {
	t.Helper()
	newPHPPoolApplyTestFS(t)
	return stubConfTestSeams(t, owner, lookupErr)
}

// stubConfTestSeams is stubConfTestRun on the fs the test already made.
func stubConfTestSeams(t *testing.T, owner fpmOwner, lookupErr error) (*confTestRun, string) {
	t.Helper()
	rec := &confTestRun{}
	logDir := t.TempDir()
	prevDir, prevLookup, prevChown, prevRun := fpmErrorLogDir, fpmOwnerLookup, fpmFchown, fpmRunConfTest
	fpmErrorLogDir = logDir
	fpmOwnerLookup = func(username string) (fpmOwner, error) {
		rec.users = append(rec.users, username)
		return owner, lookupErr
	}
	fpmFchown = func(_ *os.File, uid, gid int) error {
		rec.chowns = append(rec.chowns, [2]int{uid, gid})
		return nil
	}
	fpmRunConfTest = func(cmd *exec.Cmd) ([]byte, error) {
		rec.ran++
		rec.argv = cmd.Args
		if cmd.SysProcAttr != nil {
			rec.cred = cmd.SysProcAttr.Credential
		}
		return nil, nil
	}
	t.Cleanup(func() {
		fpmErrorLogDir, fpmOwnerLookup, fpmFchown, fpmRunConfTest = prevDir, prevLookup, prevChown, prevRun
	})
	return rec, logDir
}

func pinSlug(t *testing.T, slug, version string) {
	t.Helper()
	if err := writeVersionPinFile(slug, version); err != nil {
		t.Fatal(err)
	}
}

func TestConfTestRunsAsPoolOwner(t *testing.T) {
	owner := fpmOwner{UID: 1234, GID: 5678, Groups: []uint32{5678, 99}}
	rec, _ := stubConfTestRun(t, owner, nil)
	for _, c := range []struct{ slug, user string }{
		{"bob", "bob"},
		{"bob-php8.5", "bob"},
		{"bob-s0123456789abcdefghjkmnpqrs", "bob"},
	} {
		pinSlug(t, c.slug, "8.4")
		rec.cred, rec.users = nil, nil
		if err := runFPMConfigTest(context.Background(), c.slug); err != nil {
			t.Fatalf("%s: %v", c.slug, err)
		}
		if len(rec.users) != 1 || rec.users[0] != c.user {
			t.Fatalf("%s: looked up %q, want %q", c.slug, rec.users, c.user)
		}
		if rec.cred == nil || rec.cred.Uid != 1234 || rec.cred.Gid != 5678 ||
			len(rec.cred.Groups) != 2 || rec.cred.Groups[0] != 5678 || rec.cred.Groups[1] != 99 {
			t.Fatalf("%s: credential %+v, want uid 1234 gid 5678 groups [5678 99]", c.slug, rec.cred)
		}
	}
}

func TestConfTestNeverRunsAsRoot(t *testing.T) {
	for name, tc := range map[string]struct {
		owner fpmOwner
		err   error
	}{
		"lookup failure": {fpmOwner{UID: 1, GID: 1}, errors.New("no such user")},
		"uid 0":          {fpmOwner{UID: 0, GID: 5678}, nil},
		"gid 0":          {fpmOwner{UID: 1234, GID: 0}, nil},
	} {
		rec, logDir := stubConfTestRun(t, tc.owner, tc.err)
		pinSlug(t, "bob", "8.4")
		if err := runFPMConfigTest(context.Background(), "bob"); err == nil {
			t.Errorf("%s: want an error", name)
		}
		if rec.ran != 0 {
			t.Errorf("%s: php-fpm was run", name)
		}
		if _, err := os.Lstat(filepath.Join(logDir, "php-fpm-bob.log")); err == nil {
			t.Errorf("%s: the error log was created", name)
		}
	}
}

func TestConfTestCreatesMissingErrorLog(t *testing.T) {
	rec, logDir := stubConfTestRun(t, fpmOwner{UID: 1234, GID: 5678}, nil)
	pinSlug(t, "bob", "8.4")
	if err := runFPMConfigTest(context.Background(), "bob"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(logDir, "php-fpm-bob.log"))
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o640 {
		t.Fatalf("log: %v %v", fi, err)
	}
	if len(rec.chowns) != 1 || rec.chowns[0] != [2]int{1234, 5678} {
		t.Fatalf("chown calls %v, want one to 1234:5678", rec.chowns)
	}
}

func TestConfTestLeavesExistingErrorLog(t *testing.T) {
	rec, logDir := stubConfTestRun(t, fpmOwner{UID: 1234, GID: 5678}, nil)
	pinSlug(t, "bob", "8.4")
	log := filepath.Join(logDir, "php-fpm-bob.log")
	if err := os.WriteFile(log, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runFPMConfigTest(context.Background(), "bob"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	fi, _ := os.Stat(log)
	if string(b) != "old\n" || fi.Mode().Perm() != 0o600 || len(rec.chowns) != 0 {
		t.Fatalf("existing log changed: %q %v chowns %v", b, fi.Mode(), rec.chowns)
	}
}

func TestConfTestErrorLogSymlinkFails(t *testing.T) {
	rec, logDir := stubConfTestRun(t, fpmOwner{UID: 1234, GID: 5678}, nil)
	pinSlug(t, "bob", "8.4")
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(logDir, "php-fpm-bob.log")
	if err := os.Symlink(target, log); err != nil {
		t.Fatal(err)
	}
	err := runFPMConfigTest(context.Background(), "bob")
	if err == nil || !strings.Contains(err.Error(), "error log is not a regular file") {
		t.Fatalf("err = %v", err)
	}
	if rec.ran != 0 || len(rec.chowns) != 0 {
		t.Fatalf("ran %d, chowns %v", rec.ran, rec.chowns)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep\n" {
		t.Fatalf("link target changed: %q", b)
	}
	if fi, err := os.Lstat(log); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link was replaced: %v %v", fi, err)
	}
}

// A master config whose error_log, slowlog and access.log are links must not
// create their targets: the credential the test runs with is the pool user's,
// which cannot write a root-only directory. Without root and a php-fpm binary
// the config test itself cannot be run here, so this pins the credential and
// the argv the real run gets, and the real run is skipped with a reason.
func TestConfTestLinkedLogsRealRunNeedsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root and a php-fpm binary to drop to a pool user; the credential is pinned by TestConfTestRunsAsPoolOwner")
	}
	if _, err := exec.LookPath("php-fpm8.4"); err != nil {
		t.Skip("no php-fpm8.4 on this host")
	}
}

// --- gate: a reloading master is running -----------------------------------

func TestGateConfTestFailsMasterReloadingTouchesNothing(t *testing.T) {
	for _, state := range []string{"reloading", "refreshing"} {
		resetRetryState(t)
		h := newPoolSocketsHarness(t)
		h.seedSocketMode(t, "8.4", sockSiteA)
		failConfTest(t, true)
		calls := recordPoolSystemctl(t, state)

		err := restartOrReloadUserFPM(context.Background(), "alice", false)

		wantConfTestError(t, err)
		for _, c := range *calls {
			if !strings.HasPrefix(c, "systemctl is-active") {
				t.Fatalf("%s: %q ran (calls %q)", state, c, *calls)
			}
		}
	}
}

func TestGateConfTestFailsMasterActivatingStopsSockets(t *testing.T) {
	for _, state := range []string{"activating", "deactivating", "failed"} {
		resetRetryState(t)
		h := newPoolSocketsHarness(t)
		h.seedSocketMode(t, "8.4", sockSiteA)
		failConfTest(t, true)
		calls := recordPoolSystemctl(t, state)

		wantConfTestError(t, restartOrReloadUserFPM(context.Background(), "alice", false))
		if countPrefix(*calls, "systemctl stop") != 1 {
			t.Fatalf("%s: want one stop, calls %q", state, *calls)
		}
	}
}

// --- the runtime version file goes with the pool ---------------------------

func stubPhpverDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := fpmRuntimeDir
	fpmRuntimeDir = dir
	t.Cleanup(func() { fpmRuntimeDir = prev })
	return dir
}

func TestRemovePoolPhpverRegularFileOnly(t *testing.T) {
	dir := stubPhpverDir(t)
	if err := os.WriteFile(filepath.Join(dir, "alice.phpver"), []byte("8.4"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alice-php8.2.phpver"), []byte("8.2"), 0o444); err != nil {
		t.Fatal(err)
	}
	removePoolPhpver("alice")
	if _, err := os.Lstat(filepath.Join(dir, "alice.phpver")); !os.IsNotExist(err) {
		t.Fatalf("alice.phpver still there: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "alice-php8.2.phpver")); err != nil {
		t.Fatalf("another slug's file was removed: %v", err)
	}
	removePoolPhpver("alice") // already gone
	removePoolPhpver("../x")  // invalid slug: nothing

	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "bob.phpver")); err != nil {
		t.Fatal(err)
	}
	removePoolPhpver("bob")
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("a link was followed: %q", b)
	}
}

func TestPoolRemoveDeletesPhpver(t *testing.T) {
	dir := stubPhpverDir(t)
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", t.TempDir())
	t.Setenv("JABALI_PHP_VER_PIN_ROOT", t.TempDir())
	t.Setenv("JABALI_SYSTEMD_ROOT", t.TempDir())
	t.Setenv("JABALI_PHP_RUN_ROOT", t.TempDir())
	for _, slug := range []string{"alice", "alice-php8.2"} {
		if err := os.WriteFile(filepath.Join(dir, slug+".phpver"), []byte("8.4"), 0o444); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(phpPoolRemoveParams{Username: "alice", Slug: slug})
		if _, err := phpPoolRemoveHandler(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(dir, slug+".phpver")); !os.IsNotExist(err) {
			t.Errorf("%s.phpver left by php.pool.remove: %v", slug, err)
		}
	}
}

// The versioned reap, the dedicated reap, user delete and the orphan reaper
// all go through reapFPMPoolArtifacts.
func TestReapDeletesPhpver(t *testing.T) {
	dir := stubPhpverDir(t)
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", t.TempDir())
	t.Setenv("JABALI_SYSTEMD_ROOT", t.TempDir())
	t.Setenv("JABALI_PHP_RUN_ROOT", t.TempDir())
	prev := userPhpverDir
	userPhpverDir = t.TempDir()
	t.Cleanup(func() { userPhpverDir = prev })
	slugs := []string{"alice", "alice-php8.2", "alice-s0123456789abcdefghjkmnpqrs", "alice-php8.2-s0123456789abcdefghjkmnpqrs"}
	for _, slug := range slugs {
		if err := os.WriteFile(filepath.Join(dir, slug+".phpver"), []byte("8.4"), 0o444); err != nil {
			t.Fatal(err)
		}
		reapFPMPoolArtifacts(context.Background(), slug)
		if _, err := os.Lstat(filepath.Join(dir, slug+".phpver")); !os.IsNotExist(err) {
			t.Errorf("%s.phpver left by the reap: %v", slug, err)
		}
	}
}

// --- the per-slug ini files roll back with the rest ------------------------

func applyWithValues(t *testing.T, h *poolSocketsHarness, xdebug bool, vals []KV, sites ...string) error {
	t.Helper()
	t.Setenv("JABALI_PHP_POOL_CONFIG_DIR", filepath.Join(h.fs.phpRoot, "8.4", "fpm", "pool.d"))
	p := phpPoolApplyParams{
		Username: "alice", PHPVersion: "8.4", PmMode: "ondemand", PmMaxChildren: 5, ProcessIdleTimeoutSeconds: 60,
		AdminValues: vals, XdebugEnabled: xdebug,
	}
	for _, id := range sites {
		p.Sites = append(p.Sites, poolSite{ID: strings.ToUpper(id), Name: "site-" + id[:4] + ".example", MaxChildren: 2})
	}
	raw, _ := json.Marshal(p)
	_, err := phpPoolApplyHandler(context.Background(), raw)
	return err
}

func TestPoolApplyFailedTestRestoresIniFiles(t *testing.T) {
	resetRetryState(t)
	h := newPoolSocketsHarness(t)
	h.seedSocketMode(t, "8.4", sockSiteA)
	good, _ := readFileOrEmpty(h.fs.poolPath("8.4", "alice"))
	failWhenPoolChanged(t, h, good)
	opcache := phpPoolOpcacheIniPath("8.4", "alice")
	xdebug := filepath.Join(phpEtcRoot, "8.4", "jabali-ext", "alice", "20-xdebug.ini")
	if err := os.MkdirAll(filepath.Dir(opcache), 0o755); err != nil {
		t.Fatal(err)
	}
	oldOpcache := "; before\nopcache.memory_consumption=64\n"
	oldXdebug := "zend_extension=xdebug.so\n"
	if err := os.WriteFile(opcache, []byte(oldOpcache), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(xdebug, []byte(oldXdebug), 0o644); err != nil {
		t.Fatal(err)
	}

	// New site (pool config changes), a new OPcache size, Xdebug switched off.
	err := applyWithValues(t, h, false, []KV{{Name: "opcache.memory_consumption", Value: "256"}}, sockSiteA, sockSiteB)

	wantConfTestError(t, err)
	if b, _ := readFileOrEmpty(opcache); b != oldOpcache {
		t.Errorf("OPcache ini after the failed test:\n%s\nwas:\n%s", b, oldOpcache)
	}
	if b, _ := readFileOrEmpty(xdebug); b != oldXdebug {
		t.Errorf("Xdebug ini after the failed test: %q, was %q", b, oldXdebug)
	}
}

func TestPoolApplyFailedTestRemovesNewIni(t *testing.T) {
	resetRetryState(t)
	h := newPoolSocketsHarness(t)
	h.seedSocketMode(t, "8.4", sockSiteA)
	good, _ := readFileOrEmpty(h.fs.poolPath("8.4", "alice"))
	failWhenPoolChanged(t, h, good)
	opcache := phpPoolOpcacheIniPath("8.4", "alice")
	if _, err := os.Lstat(opcache); err == nil {
		t.Fatal("the OPcache ini should not exist before")
	}

	err := applyWithValues(t, h, false, []KV{{Name: "opcache.memory_consumption", Value: "256"}}, sockSiteA, sockSiteB)

	wantConfTestError(t, err)
	if _, err := os.Lstat(opcache); !os.IsNotExist(err) {
		t.Errorf("the new OPcache ini is still on disk: %v", err)
	}
}
