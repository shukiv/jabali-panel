package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestUsernameForSlug(t *testing.T) {
	cases := map[string]string{
		"alice":         "alice",
		"alice-php8.2":  "alice",
		"bob_1-php8.15": "bob_1",
		"pma":           "pma",
	}
	for slug, want := range cases {
		if got := usernameForSlug(slug); got != want {
			t.Errorf("usernameForSlug(%q) = %q, want %q", slug, got, want)
		}
	}
}

func TestPhpPoolReapOrphans_ReapsOnlyOrphans(t *testing.T) {
	dir := t.TempDir()
	fpmDir := t.TempDir()
	sysDir := t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", fpmDir)
	t.Setenv("JABALI_SYSTEMD_ROOT", sysDir)

	oldDir := userPhpverDir
	userPhpverDir = dir
	defer func() { userPhpverDir = oldDir }()

	// Only "dave" has a surviving OS account (tests the OS-user safety belt).
	oldLookup := osUserExists
	osUserExists = func(u string) bool { return u == "dave" }
	defer func() { osUserExists = oldLookup }()

	for _, slug := range []string{"alice", "bob", "carol-php8.2", "dave", "pma"} {
		if err := os.WriteFile(filepath.Join(dir, slug), []byte("8.4"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fpmDir, slug+".conf"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	params, _ := json.Marshal(map[string]any{"keep_usernames": []string{"alice"}})
	out, err := phpPoolReapOrphansHandler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler err: %v", err)
	}
	resp := out.(phpPoolReapOrphansResponse)
	got := append([]string(nil), resp.Reaped...)
	sort.Strings(got)
	want := []string{"bob", "carol-php8.2"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("reaped = %v, want %v", got, want)
	}

	// alice (keep-list), dave (OS guard), pma (system-reserved) must survive.
	for _, keep := range []string{"alice", "dave", "pma"} {
		if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
			t.Errorf("expected pin file %q to survive: %v", keep, err)
		}
	}
	// Reaped slugs' pin files + confs are gone.
	for _, gone := range []string{"bob", "carol-php8.2"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("expected pin %q removed, err=%v", gone, err)
		}
		if _, err := os.Stat(filepath.Join(fpmDir, gone+".conf")); !os.IsNotExist(err) {
			t.Errorf("expected conf %q removed, err=%v", gone, err)
		}
	}
}

func TestPhpPoolReapOrphans_NilKeepRefused(t *testing.T) {
	if out, err := phpPoolReapOrphansHandler(context.Background(), []byte(`{}`)); err == nil {
		t.Fatalf("expected error for missing keep_usernames, got %v", out)
	}
}

func TestReapUserFPMPools_RemovesDefaultAndVersionedOnly(t *testing.T) {
	dir := t.TempDir()
	fpmDir := t.TempDir()
	sysDir := t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", fpmDir)
	t.Setenv("JABALI_SYSTEMD_ROOT", sysDir)
	oldDir := userPhpverDir
	userPhpverDir = dir
	defer func() { userPhpverDir = oldDir }()

	for _, slug := range []string{"alice", "alice-php8.2", "bob"} {
		os.WriteFile(filepath.Join(dir, slug), []byte("8.4"), 0o644)
		os.WriteFile(filepath.Join(fpmDir, slug+".conf"), []byte("x"), 0o644)
	}

	reapUserFPMPools(context.Background(), "alice")

	for _, gone := range []string{"alice", "alice-php8.2"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("expected %q pin removed, err=%v", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "bob")); err != nil {
		t.Errorf("expected bob pin (other user) to survive: %v", err)
	}
}

// dedUlid is a valid lowercase ULID (26 chars, no i/l/o/u), the form the panel
// writes after "-s" in a dedicated master's slug (GH #2680).
const dedUlid = "01m8vp1fn0hdymv0hq2j5p7bq0"

func TestUsernameForSlug_Dedicated(t *testing.T) {
	cases := map[string]string{
		"alice-s" + dedUlid:         "alice",
		"alice-php8.2-s" + dedUlid:  "alice",
		"bob_1-php8.15-s" + dedUlid: "bob_1",
		// A legal username that happens to look like a dedicated slug is not
		// alice's master: its own slug parses as owner "a". Ownership checks
		// therefore compare usernameForSlug(slug) == user exactly (decision 6).
		"a-s" + dedUlid: "a",
	}
	for slug, want := range cases {
		if got := usernameForSlug(slug); got != want {
			t.Errorf("usernameForSlug(%q) = %q, want %q", slug, got, want)
		}
	}
}

// Decision 6: user "a-s<ULID>" is legal for user create but has no PHP pool.
// Its name must never make reapUserFPMPools remove the files of user "a".
func TestReapUserFPMPools_DashUserCollisionKeepsOwnerFiles(t *testing.T) {
	dir := t.TempDir()
	fpmDir := t.TempDir()
	sysDir := t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", fpmDir)
	t.Setenv("JABALI_SYSTEMD_ROOT", sysDir)
	oldDir := userPhpverDir
	userPhpverDir = dir
	defer func() { userPhpverDir = oldDir }()

	ded := "a-s" + dedUlid
	os.WriteFile(filepath.Join(dir, ded), []byte("8.4"), 0o644)
	os.WriteFile(filepath.Join(fpmDir, ded+".conf"), []byte("x"), 0o644)

	reapUserFPMPools(context.Background(), ded) // dash user: refused outright
	if _, err := os.Stat(filepath.Join(dir, ded)); err != nil {
		t.Fatalf("user %q reap removed user a's dedicated pin: %v", ded, err)
	}
	if _, err := os.Stat(filepath.Join(fpmDir, ded+".conf")); err != nil {
		t.Fatalf("user %q reap removed user a's dedicated conf: %v", ded, err)
	}
}

func TestReapUserFPMPools_RemovesDedicatedMaster(t *testing.T) {
	dir := t.TempDir()
	fpmDir := t.TempDir()
	sysDir := t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", fpmDir)
	t.Setenv("JABALI_SYSTEMD_ROOT", sysDir)
	oldDir := userPhpverDir
	userPhpverDir = dir
	defer func() { userPhpverDir = oldDir }()

	ded := "alice-s" + dedUlid
	other := "alicex-s" + dedUlid
	for _, slug := range []string{ded, other} {
		os.WriteFile(filepath.Join(dir, slug), []byte("8.4"), 0o644)
		os.WriteFile(filepath.Join(fpmDir, slug+".conf"), []byte("x"), 0o644)
		os.MkdirAll(filepath.Join(sysDir, "jabali-fpm@"+slug+".service.d"), 0o755)
	}

	reapUserFPMPools(context.Background(), "alice")

	if _, err := os.Stat(filepath.Join(dir, ded)); !os.IsNotExist(err) {
		t.Errorf("alice's dedicated pin survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fpmDir, ded+".conf")); !os.IsNotExist(err) {
		t.Errorf("alice's dedicated conf survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sysDir, "jabali-fpm@"+ded+".service.d")); !os.IsNotExist(err) {
		t.Errorf("alice's dedicated drop-in dir survived: %v", err)
	}
	// alicex is another account: its slug only shares a prefix.
	if _, err := os.Stat(filepath.Join(dir, other)); err != nil {
		t.Errorf("alicex's dedicated pin was removed by alice's reap: %v", err)
	}
}

func TestPhpPoolReapOrphans_KeepsLiveUsersDedicatedMaster(t *testing.T) {
	dir := t.TempDir()
	fpmDir := t.TempDir()
	sysDir := t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", fpmDir)
	t.Setenv("JABALI_SYSTEMD_ROOT", sysDir)
	oldDir := userPhpverDir
	userPhpverDir = dir
	defer func() { userPhpverDir = oldDir }()
	oldLookup := osUserExists
	osUserExists = func(string) bool { return false }
	defer func() { osUserExists = oldLookup }()

	live := "alice-s" + dedUlid
	gone := "bob-s" + dedUlid
	for _, slug := range []string{live, gone} {
		os.WriteFile(filepath.Join(dir, slug), []byte("8.4"), 0o644)
	}
	params, _ := json.Marshal(map[string]any{"keep_usernames": []string{"alice"}})
	out, err := phpPoolReapOrphansHandler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler err: %v", err)
	}
	if got := out.(phpPoolReapOrphansResponse).Reaped; len(got) != 1 || got[0] != gone {
		t.Fatalf("reaped = %v, want [%s]", got, gone)
	}
	if _, err := os.Stat(filepath.Join(dir, live)); err != nil {
		t.Errorf("live user's dedicated master was reaped: %v", err)
	}
}
