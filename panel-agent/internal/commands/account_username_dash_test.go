package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A username with "-" or a leading "_" is a valid account name. These tests
// check that each verb family past its username check gets beyond it.

var dashAccounts = []string{"zz-x", "_zz"}

func notInvalidUsername(t *testing.T, what, user string, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "invalid username") {
		t.Errorf("%s(%q): %v", what, user, err)
	}
}

func TestDashUsername_HandlersPassValidation(t *testing.T) {
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	ctx := context.Background()
	call := func(h func(context.Context, json.RawMessage) (any, error), v any) error {
		raw, _ := json.Marshal(v)
		_, err := h(ctx, raw)
		return err
	}
	for _, u := range dashAccounts {
		notInvalidUsername(t, "php.pool.apply", u, call(phpPoolApplyHandler, phpPoolApplyParams{Username: u, PHPVersion: "9.9"}))
		notInvalidUsername(t, "php.pool.remove", u, call(phpPoolRemoveHandler, phpPoolRemoveParams{Username: u}))
		notInvalidUsername(t, "php.opcache.reset", u, call(phpOpcacheResetHandler, phpOpcacheResetParams{Username: u, Slug: u}))
		notInvalidUsername(t, "php.cli.default", u, call(phpCLIDefaultSetHandler, phpCLIDefaultParams{Username: u, Version: "8.2"}))
		notInvalidUsername(t, "composer.default", u, call(composerDefaultSetHandler, composerDefaultParams{Username: u, Channel: "lts"}))
		notInvalidUsername(t, "php.pool.cpu", u, call(phpPoolCPUHandler, phpPoolCPUParams{Username: u}))
		notInvalidUsername(t, "sendmail.cred.ensure", u, call(sendmailCredEnsureHandler, sendmailCredEnsureParams{Username: u, Domain: "a.test"}))
		notInvalidUsername(t, "sendmail.cred.remove", u, call(sendmailCredRemoveHandler, sendmailCredRemoveParams{Username: u, Domain: "a.test"}))
		notInvalidUsername(t, "ensureUserCLIPHP", u, ensureUserCLIPHP(u, "8.2"))
		if _, why := mailRelayResolveSenderWhy(u); why == "invalid username" {
			t.Errorf("mail relay sender %q refused as invalid username", u)
		}
	}
}

func mailRelayResolveSenderWhy(u string) (string, string) {
	_, _, why := mailRelayResolveSender(mailRelaySender{Username: u})
	return u, why
}

// domain.create builds the tenant logs dir and the error-log paths for a dash
// account like any other.
func TestDashUsername_LogsDirAndErrorLog(t *testing.T) {
	home := t.TempDir()
	prev := userLogsHomeRoot
	userLogsHomeRoot = home
	t.Cleanup(func() { userLogsHomeRoot = prev })
	prevDir := phpErrorLogrotateDir
	phpErrorLogrotateDir = t.TempDir()
	t.Cleanup(func() { phpErrorLogrotateDir = prevDir })
	for _, u := range dashAccounts {
		if _, err := ensureUserLogsDir(u); err != nil {
			t.Errorf("ensureUserLogsDir(%q): %v", u, err)
		}
		if got := phpErrorLogPath(u, "a.test"); got != "/home/"+u+"/logs/a.test.php-error.log" {
			t.Errorf("phpErrorLogPath(%q) = %q", u, got)
		}
		if err := writePHPErrorLogrotate(u); err != nil {
			t.Errorf("writePHPErrorLogrotate(%q): %v", u, err)
		}
	}
}

// Reaping a dash account's pools removes its own and leaves the sibling
// account that shares its leading part.
func TestDashUsername_ReapUserFPMPools(t *testing.T) {
	dir, fpmDir, sysDir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	t.Setenv("JABALI_FPM_CONFIG_ROOT", fpmDir)
	t.Setenv("JABALI_SYSTEMD_ROOT", sysDir)
	oldDir := userPhpverDir
	userPhpverDir = dir
	defer func() { userPhpverDir = oldDir }()

	slugs := []string{"zz-x", "zz-x-php8.2", "zz", "zz-y", "zz-y-php8.2", "zz-php-x"}
	for _, s := range slugs {
		os.WriteFile(filepath.Join(dir, s), []byte("8.4"), 0o644)
		os.WriteFile(filepath.Join(fpmDir, s+".conf"), []byte("x"), 0o644)
	}
	reapUserFPMPools(context.Background(), "zz-x")
	for _, s := range []string{"zz-x", "zz-x-php8.2"} {
		if _, err := os.Stat(filepath.Join(dir, s)); !os.IsNotExist(err) {
			t.Errorf("pin %q survived: %v", s, err)
		}
	}
	for _, s := range []string{"zz", "zz-y", "zz-y-php8.2", "zz-php-x"} {
		if _, err := os.Stat(filepath.Join(dir, s)); err != nil {
			t.Errorf("pin %q of another account was removed: %v", s, err)
		}
	}
	// Account "zz" owns "zz" only, never "zz-php-x" (another account's name).
	reapUserFPMPools(context.Background(), "zz")
	if _, err := os.Stat(filepath.Join(dir, "zz-php-x")); err != nil {
		t.Errorf("pin zz-php-x removed by reaping zz: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "zz-y")); err != nil {
		t.Errorf("pin zz-y removed by reaping zz: %v", err)
	}
}

// User "a" must not reach the default pool of account "a-php-x" through the
// "<user>-php" prefix.
func TestPoolOwnership_PrefixSharingAccountRefused(t *testing.T) {
	stubPHPIniBaseline(t, map[string]string{}, nil)
	stubPoolConfs(t, map[string]string{"jabali-a.conf": alicePoolConf, "jabali-a-php-x.conf": alicePoolConf, "jabali-a-php8.2.conf": alicePoolConf})

	p := aliceParams()
	p.Username = "a"
	p.FPMSocket = "/run/php/jabali-a-php-x/fpm.sock"
	if _, err := poolOpenBasedirForVhost(p); err == nil {
		t.Error("user a was given the pool of account a-php-x")
	}
	p.FPMSocket = "/run/php/jabali-a-php8.2/fpm.sock"
	if _, err := poolOpenBasedirForVhost(p); err != nil {
		t.Errorf("user a refused its own versioned pool: %v", err)
	}
	if ownerPoolSocket("/run/php/jabali-a-php-x/fpm.sock", "a") {
		t.Error("ownerPoolSocket: user a owns a-php-x")
	}
	// Nextcloud's pool lookup: user a-b reads its own version, user a is refused
	// a-php-x's pool.
	poolFixture(t, vhostWith("/run/php/jabali-a-b-php8.3/fpm.sock"))
	if pool, err := domainFPMPool("cloud.example.com", "a-b"); err != nil || pool.PHPVersion != "8.3" {
		t.Errorf("a-b own versioned pool: %+v, %v", pool, err)
	}
	if _, err := domainFPMPool("cloud.example.com", "a"); err == nil {
		t.Error("user a was given the pool of account a-b")
	}
	poolFixture(t, vhostWith("/run/php/jabali-a-php-x/fpm.sock"))
	if _, err := domainFPMPool("cloud.example.com", "a"); err == nil {
		t.Error("user a was given the pool of account a-php-x")
	}
}
