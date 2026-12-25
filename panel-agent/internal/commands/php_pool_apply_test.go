package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestPHPPoolApplyHandler(t *testing.T) {
	tests := []struct {
		name      string
		input     phpPoolApplyParams
		wantError bool
		wantCode  string
	}{
		// Valid-params happy path is intentionally not unit-tested:
		// it would require the pool template on disk AND real systemctl
		// reload, both of which the plan forbids in validation-only
		// tests. The happy path is covered by the E2E test in step 9.

		// Username validation
		{
			name: "invalid: empty username",
			input: phpPoolApplyParams{
				Username:                  "",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: username starts with digit",
			input: phpPoolApplyParams{
				Username:                  "1alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: username contains uppercase",
			input: phpPoolApplyParams{
				Username:                  "Alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: username contains space",
			input: phpPoolApplyParams{
				Username:                  "alice bob",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: username contains backslash",
			input: phpPoolApplyParams{
				Username:                  `alice\bob`,
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: username too long (>32 chars)",
			input: phpPoolApplyParams{
				Username:                  "a1234567890123456789012345678901234",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},

		// PHP version validation
		{
			name: "invalid: missing PHP version",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: malformed PHP version",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},

		// PM mode validation
		{
			name: "invalid: bad pm_mode",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "badmode",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},

		// PM max children validation
		{
			name: "invalid: zero pm_max_children",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             0,
				ProcessIdleTimeoutSeconds: 60,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},

		// Process idle timeout validation
		{
			name: "invalid: zero process_idle_timeout_seconds",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 0,
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},

		// Admin value validation
		{
			name: "invalid: forbidden admin_value directive",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
				AdminValues: []KV{
					{Name: "open_basedir", Value: "/home/alice"},
				},
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: unknown admin_value directive",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
				AdminValues: []KV{
					{Name: "unknown_directive", Value: "value"},
				},
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},

		// Admin flag validation
		{
			name: "invalid: unknown admin_flag directive",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
				AdminFlags: []KV{
					{Name: "unknown_flag", Value: "on"},
				},
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: admin_flag bad value",
			input: phpPoolApplyParams{
				Username:                  "alice",
				PHPVersion:                "8.4",
				PmMode:                    "ondemand",
				PmMaxChildren:             20,
				ProcessIdleTimeoutSeconds: 60,
				AdminFlags: []KV{
					{Name: "display_errors", Value: "maybe"},
				},
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, _ := json.Marshal(tt.input)

			_, err := phpPoolApplyHandler(context.Background(), params)

			if (err != nil) != tt.wantError {
				t.Errorf("wantError=%v, got err=%v", tt.wantError, err)
			}

			if tt.wantError && err != nil {
				aerr, ok := err.(*agentwire.AgentError)
				if !ok {
					t.Errorf("expected AgentError, got %T: %v", err, err)
				} else if aerr.Code != tt.wantCode {
					t.Errorf("wantCode=%s, got code=%s: %s", tt.wantCode, aerr.Code, aerr.Message)
				}
			}
		})
	}
}

// TestPoolApplyVersionPin tests the version pin file lifecycle.
func TestPoolApplyVersionPin(t *testing.T) {
	tmpDir := t.TempDir()
	os.Setenv("JABALI_PHP_VER_PIN_ROOT", filepath.Join(tmpDir, "user-phpver"))
	os.Setenv("JABALI_FPM_CONFIG_ROOT", filepath.Join(tmpDir, "fpm"))
	defer func() {
		os.Unsetenv("JABALI_PHP_VER_PIN_ROOT")
		os.Unsetenv("JABALI_FPM_CONFIG_ROOT")
	}()

	// Test readVersionPinFile on non-existent file
	ver, err := readVersionPinFile("testuser")
	if err != nil {
		t.Errorf("readVersionPinFile on non-existent should return empty string, got err: %v", err)
	}
	if ver != "" {
		t.Errorf("expected empty version for non-existent file, got: %s", ver)
	}

	// Test writeVersionPinFile
	if err := writeVersionPinFile("testuser", "8.5"); err != nil {
		t.Fatalf("writeVersionPinFile failed: %v", err)
	}

	// Verify file was written
	pinPath := filepath.Join(tmpDir, "user-phpver", "testuser")
	if _, err := os.Stat(pinPath); err != nil {
		t.Fatalf("version pin file not created: %v", err)
	}

	// Verify content
	ver, err = readVersionPinFile("testuser")
	if err != nil {
		t.Fatalf("readVersionPinFile after write failed: %v", err)
	}
	if ver != "8.5" {
		t.Errorf("expected version 8.5, got: %s", ver)
	}
}

// TestPerUserFPMConfig tests per-user FPM config generation.
func TestPerUserFPMConfig(t *testing.T) {
	tmpDir := t.TempDir()
	os.Setenv("JABALI_FPM_CONFIG_ROOT", filepath.Join(tmpDir, "fpm"))
	defer os.Unsetenv("JABALI_FPM_CONFIG_ROOT")

	if err := writePerUserFPMConfig("testuser", "8.5", 20); err != nil {
		t.Fatalf("writePerUserFPMConfig failed: %v", err)
	}

	confPath := filepath.Join(tmpDir, "fpm", "testuser.conf")
	if _, err := os.Stat(confPath); err != nil {
		t.Fatalf("FPM config file not created: %v", err)
	}

	content, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("failed to read config: %v", err)
	}

	contentStr := string(content)
	// No PID file: systemd tracks the master, and the master runs in the
	// foreground.
	if strings.Contains(contentStr, "pid =") {
		t.Errorf("config has a pid directive:\n%s", contentStr)
	}
	if !strings.Contains(contentStr, "error_log = /var/log/php-fpm-testuser.log") {
		t.Errorf("config missing error_log directive")
	}
	if !strings.Contains(contentStr, "include=/etc/php/8.5/fpm/pool.d/jabali-testuser.conf") {
		t.Errorf("config missing include directive")
	}
	// GH #2680: without it a reload (USR2) left in-flight requests hanging.
	if !strings.Contains(contentStr, "\nprocess_control_timeout = 10s\n") {
		t.Errorf("config missing process_control_timeout = 10s:\n%s", contentStr)
	}
	// GH #2680: the account total is the master-wide cap.
	if !strings.Contains(contentStr, "\nprocess.max = 20\n") {
		t.Errorf("config missing process.max = 20:\n%s", contentStr)
	}
	if err := writePerUserFPMConfig("testuser", "8.5", 0); err != nil {
		t.Fatalf("writePerUserFPMConfig(0) failed: %v", err)
	}
	if b, _ := os.ReadFile(confPath); strings.Contains(string(b), "process.max") {
		t.Errorf("process.max must be omitted when the cap is 0:\n%s", b)
	}
}

// --- GH #329: per-domain PHP version (versioned pool slug) ---

// TestPoolApplySlugRejectsBadSlug verifies the handler rejects a malformed
// slug before any filesystem work (pure validation).
func TestPoolApplySlugRejectsBadSlug(t *testing.T) {
	for _, bad := range []string{"Alice-php8.2", "alice/php8.2", "alice-php8.2/../x", ".."} {
		p := phpPoolApplyParams{
			Username:                  "alice",
			PHPVersion:                "8.4",
			Slug:                      bad,
			PmMode:                    "ondemand",
			PmMaxChildren:             20,
			ProcessIdleTimeoutSeconds: 60,
		}
		raw, _ := json.Marshal(p)
		_, err := phpPoolApplyHandler(context.Background(), raw)
		if err == nil {
			t.Errorf("slug %q: expected error, got nil", bad)
			continue
		}
		ae, ok := err.(*agentwire.AgentError)
		if !ok || ae.Code != agentwire.CodeInvalidArgument {
			t.Errorf("slug %q: expected InvalidArgument, got %v", bad, err)
		}
	}
}

func TestPHPPoolApplyMissingHomeFailsBeforeWriting(t *testing.T) {
	fs := newPHPPoolApplyTestFS(t)
	fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\n")
	if err := os.Remove(filepath.Join(userLogsHomeRoot, "alice")); err != nil {
		t.Fatalf("remove test home: %v", err)
	}

	_, err := fs.apply(t, "8.4", "alice", false)
	agentErr, ok := err.(*agentwire.AgentError)
	if !ok {
		t.Fatalf("apply error = %v, want AgentError", err)
	}
	if agentErr.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("apply error code = %q, want %q", agentErr.Code, agentwire.CodeFailedPrecondition)
	}
	if agentErr.Message != "user alice does not exist" {
		t.Fatalf("apply error message = %q", agentErr.Message)
	}
	if _, statErr := os.Lstat(fs.poolPath("8.4", "alice")); !os.IsNotExist(statErr) {
		t.Fatalf("pool config stat error = %v, want no config written", statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(fs.root, "pins", "alice")); !os.IsNotExist(statErr) {
		t.Fatalf("version pin stat error = %v, want no pin written", statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(userLogsHomeRoot, "alice")); !os.IsNotExist(statErr) {
		t.Fatalf("home stat error = %v, want missing home left untouched", statErr)
	}
}

// TestPoolHelpersSlugKeyed verifies the per-master FPM config, version pin,
// and systemd drop-in are all keyed by the SLUG, not the username — so a
// versioned pool writes its own parallel set of files and never clobbers the
// default per-user pool.
func TestPoolHelpersSlugKeyed(t *testing.T) {
	tmp := t.TempDir()
	os.Setenv("JABALI_FPM_CONFIG_ROOT", filepath.Join(tmp, "fpm"))
	os.Setenv("JABALI_PHP_VER_PIN_ROOT", filepath.Join(tmp, "user-phpver"))
	os.Setenv("JABALI_SYSTEMD_ROOT", filepath.Join(tmp, "systemd"))
	os.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	defer func() {
		os.Unsetenv("JABALI_FPM_CONFIG_ROOT")
		os.Unsetenv("JABALI_PHP_VER_PIN_ROOT")
		os.Unsetenv("JABALI_SYSTEMD_ROOT")
		os.Unsetenv("JABALI_PHP_POOL_SKIP_RELOAD")
	}()
	if err := os.MkdirAll(filepath.Join(tmp, "systemd"), 0755); err != nil {
		t.Fatal(err)
	}

	const slug = "alice-php8.2"

	// Per-master FPM config keyed by slug.
	if err := writePerUserFPMConfig(slug, "8.2", 0); err != nil {
		t.Fatalf("writePerUserFPMConfig: %v", err)
	}
	conf, err := os.ReadFile(filepath.Join(tmp, "fpm", slug+".conf"))
	if err != nil {
		t.Fatalf("slug fpm conf not created: %v", err)
	}
	cs := string(conf)
	if strings.Contains(cs, "pid =") {
		t.Errorf("slug master config has a pid directive: %s", cs)
	}
	if !strings.Contains(cs, "include=/etc/php/8.2/fpm/pool.d/jabali-alice-php8.2.conf") {
		t.Errorf("include not slug-keyed: %s", cs)
	}
	// The default per-user config must NOT have been written.
	if _, err := os.Stat(filepath.Join(tmp, "fpm", "alice.conf")); !os.IsNotExist(err) {
		t.Errorf("versioned apply must not write the default alice.conf")
	}

	// Version pin keyed by slug.
	if err := writeVersionPinFile(slug, "8.2"); err != nil {
		t.Fatalf("writeVersionPinFile: %v", err)
	}
	if ver, _ := readVersionPinFile(slug); ver != "8.2" {
		t.Errorf("slug pin = %q, want 8.2", ver)
	}
	if _, err := os.Stat(filepath.Join(tmp, "user-phpver", "alice")); !os.IsNotExist(err) {
		t.Errorf("versioned apply must not write the default user pin")
	}

	// systemd drop-in for the versioned instance points at the real user +
	// existing slice.
	if err := ensureVersionedFPMDropin(context.Background(), slug, "alice"); err != nil {
		t.Fatalf("ensureVersionedFPMDropin: %v", err)
	}
	dropin, err := os.ReadFile(filepath.Join(tmp, "systemd", "jabali-fpm@"+slug+".service.d", "slice.conf"))
	if err != nil {
		t.Fatalf("drop-in not created: %v", err)
	}
	ds := string(dropin)
	for _, want := range []string{"Slice=jabali-user-alice.slice", "User=alice", "Group=alice"} {
		if !strings.Contains(ds, want) {
			t.Errorf("drop-in missing %q: %s", want, ds)
		}
	}
}

// An admin_value is rendered raw into the pool conf, so a newline in it would
// add a line past the directive allowlist and forbiddenDirectives. Any control
// character is refused. validatePoolIniOverrides is called directly: the
// handler checks /etc/php/<ver>/fpm/pool.d first, which a CI runner lacks.
func TestPoolApplyRejectsControlCharInAdminValue(t *testing.T) {
	for _, v := range []string{
		"256M\nphp_admin_value[open_basedir] = /",
		"256M\r\nuser = root",
		"256M\x00",
		"256M\t",
	} {
		err := validatePoolIniOverrides([]KV{{Name: "memory_limit", Value: v}}, nil)
		if err == nil || err.Code != agentwire.CodeInvalidArgument || !strings.Contains(err.Message, "control character") {
			t.Fatalf("value %q: err = %v, want invalid_argument naming the control character", v, err)
		}
	}
	if err := validatePoolIniOverrides([]KV{{Name: "memory_limit", Value: "256M"}, {Name: "date.timezone", Value: "Europe/Berlin"}},
		[]KV{{Name: "log_errors", Value: "off"}}); err != nil {
		t.Fatalf("clean overrides refused: %v", err)
	}
}

// Decision 6 / section 1: apply accepts a dedicated slug only for its owner,
// and accepts the widened length (32-char user + -php10.10 + -s<ULID>).
func TestPoolApplyDedicatedSlugOwnership(t *testing.T) {
	mk := func(user, slug string) error {
		raw, _ := json.Marshal(phpPoolApplyParams{
			Username: user, PHPVersion: "8.4", Slug: slug, PmMode: "ondemand",
			PmMaxChildren: 4, ProcessIdleTimeoutSeconds: 60,
		})
		_, err := phpPoolApplyHandler(context.Background(), raw)
		return err
	}
	if err := mk("alice", "bob-s"+dedUlid); err == nil {
		t.Fatal("apply accepted bob's dedicated slug for alice")
	} else if ae, ok := err.(*agentwire.AgentError); !ok || ae.Code != agentwire.CodeInvalidArgument {
		t.Fatalf("foreign slug: want InvalidArgument, got %v", err)
	}
	long := "abcdefghijklmnopqrstuvwxyz012345" // 32 chars
	if len(long) != 32 {
		t.Fatal("fixture length")
	}
	if !phpPoolSlugRegex.MatchString(long + "-php10.10-s" + dedUlid) {
		t.Fatal("69-char dedicated slug rejected by phpPoolSlugRegex")
	}
}

func TestPHPPoolApplyPreservesPoolAcrossRenderFailureAndReapply(t *testing.T) {
	t.Run("render failure same version preserves existing pool", func(t *testing.T) {
		fs := newPHPPoolApplyTestFS(t)
		old := fs.writePool(t, "8.4", "alice", "old pool bytes\n")
		fs.setTemplate(t, "{{")

		_, err := fs.apply(t, "8.4", "alice", false)
		if err == nil {
			t.Fatal("apply with malformed template succeeded")
		}
		if got := fs.readPool(t, "8.4", "alice"); got != old {
			t.Fatalf("existing pool changed after render failure: got %q, want %q", got, old)
		}
	})

	t.Run("render failure during version switch preserves old pool", func(t *testing.T) {
		fs := newPHPPoolApplyTestFS(t)
		old := fs.writePool(t, "8.4", "alice", "old 8.4 pool bytes\n")
		fs.setTemplate(t, "{{")

		_, err := fs.apply(t, "8.6", "alice", false)
		if err == nil {
			t.Fatal("apply with malformed template succeeded")
		}
		if got := fs.readPool(t, "8.4", "alice"); got != old {
			t.Fatalf("old-version pool changed after render failure: got %q, want %q", got, old)
		}
	})

	t.Run("success replaces same-version pool without temp files", func(t *testing.T) {
		fs := newPHPPoolApplyTestFS(t)
		fs.writePool(t, "8.4", "alice", "old pool bytes\n")
		fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\n")

		if _, err := fs.apply(t, "8.4", "alice", false); err != nil {
			t.Fatalf("apply: %v", err)
		}
		got := fs.readPool(t, "8.4", "alice")
		if got == "old pool bytes\n" || !strings.Contains(got, "[jabali-alice]") {
			t.Fatalf("pool was not replaced with rendered content: %q", got)
		}
		entries, err := os.ReadDir(filepath.Join(fs.phpRoot, "8.4", "fpm", "pool.d"))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".tmp-") {
				t.Fatalf("temporary file left behind: %s", entry.Name())
			}
		}
	})

	t.Run("success switches version and removes old pool", func(t *testing.T) {
		fs := newPHPPoolApplyTestFS(t)
		fs.writePool(t, "8.4", "alice", "old pool bytes\n")
		fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\n")

		if _, err := fs.apply(t, "8.6", "alice", false); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if _, err := os.Stat(fs.poolPath("8.4", "alice")); !os.IsNotExist(err) {
			t.Fatalf("old-version pool still exists, stat err = %v", err)
		}
		if got := fs.readPool(t, "8.6", "alice"); !strings.Contains(got, "[jabali-alice]") {
			t.Fatalf("new-version pool has unexpected content: %q", got)
		}
	})

	t.Run("additive versioned slug preserves default pool", func(t *testing.T) {
		fs := newPHPPoolApplyTestFS(t)
		old := fs.writePool(t, "8.4", "alice", "default pool bytes\n")
		fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\n")

		if _, err := fs.apply(t, "8.6", "alice-php8.6", true); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if got := fs.readPool(t, "8.4", "alice"); got != old {
			t.Fatalf("default pool changed: got %q, want %q", got, old)
		}
	})
}

type phpPoolApplyTestFS struct {
	root    string
	phpRoot string
}

func newPHPPoolApplyTestFS(t *testing.T) *phpPoolApplyTestFS {
	t.Helper()
	root := t.TempDir()
	phpRoot := filepath.Join(root, "php")
	for _, version := range []string{"8.4", "8.6"} {
		if err := os.MkdirAll(filepath.Join(phpRoot, version, "fpm", "pool.d"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	oldPHPRoot := phpEtcRoot
	oldLockDir := poolApplyLockDir
	oldBinaryPath := phpFPMBinaryPath
	oldLogsRoot := userLogsHomeRoot
	oldLookup, oldExists, oldCLIHome := lookupOSUser, osUserExists, userCLIPHPHomeRoot
	phpEtcRoot = phpRoot
	poolApplyLockDir = filepath.Join(root, "run")
	userLogsHomeRoot = filepath.Join(root, "home")
	userCLIPHPHomeRoot = filepath.Join(root, "cli-home")
	lookupOSUser = func(username string) (*user.User, error) {
		if username != "alice" {
			return nil, fmt.Errorf("missing test user %s", username)
		}
		return &user.User{Username: username, Uid: "0", Gid: "0"}, nil
	}
	osUserExists = func(username string) bool { return username == "alice" }
	if err := os.MkdirAll(filepath.Join(userLogsHomeRoot, "alice"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(userCLIPHPHomeRoot, "alice"), 0o700); err != nil {
		t.Fatal(err)
	}
	phpFPMBinaryPath = func(string) string {
		path := filepath.Join(root, "php-fpm")
		if err := os.WriteFile(path, []byte("test binary placeholder"), 0755); err != nil {
			t.Fatalf("write fake fpm binary: %v", err)
		}
		return path
	}
	t.Cleanup(func() {
		phpEtcRoot = oldPHPRoot
		poolApplyLockDir = oldLockDir
		phpFPMBinaryPath = oldBinaryPath
		userLogsHomeRoot = oldLogsRoot
		lookupOSUser, osUserExists, userCLIPHPHomeRoot = oldLookup, oldExists, oldCLIHome
	})
	// The config test runs as the pool's user; tests have none to drop to.
	oldOwner, oldLogDir, oldChown, oldRun := fpmOwnerLookup, fpmErrorLogDir, fpmFchown, fpmRunConfTest
	fpmOwnerLookup = func(string) (fpmOwner, error) { return fpmOwner{UID: 1234, GID: 5678}, nil }
	fpmErrorLogDir = filepath.Join(root, "log")
	if err := os.MkdirAll(fpmErrorLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fpmFchown = func(*os.File, int, int) error { return nil }
	fpmRunConfTest = func(cmd *exec.Cmd) ([]byte, error) { cmd.SysProcAttr = nil; return cmd.CombinedOutput() }
	t.Cleanup(func() {
		fpmOwnerLookup, fpmErrorLogDir, fpmFchown, fpmRunConfTest = oldOwner, oldLogDir, oldChown, oldRun
	})
	t.Setenv("JABALI_PHP_POOL_CONFIG_DIR", filepath.Join(phpRoot, "8.4", "fpm", "pool.d"))
	t.Setenv("JABALI_PHP_VER_PIN_ROOT", filepath.Join(root, "pins"))
	t.Setenv("JABALI_FPM_CONFIG_ROOT", filepath.Join(root, "fpm"))
	t.Setenv("JABALI_SYSTEMD_ROOT", filepath.Join(root, "systemd"))
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	return &phpPoolApplyTestFS{root: root, phpRoot: phpRoot}
}

func (fs *phpPoolApplyTestFS) setTemplate(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fs.root, "pool.tmpl"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JABALI_PHP_POOL_TEMPLATE_PATH", filepath.Join(fs.root, "pool.tmpl"))
}

func (fs *phpPoolApplyTestFS) poolPath(version, slug string) string {
	return filepath.Join(fs.phpRoot, version, "fpm", "pool.d", "jabali-"+slug+".conf")
}

func (fs *phpPoolApplyTestFS) writePool(t *testing.T, version, slug, content string) string {
	t.Helper()
	if err := os.WriteFile(fs.poolPath(version, slug), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return content
}

func (fs *phpPoolApplyTestFS) readPool(t *testing.T, version, slug string) string {
	t.Helper()
	b, err := os.ReadFile(fs.poolPath(version, slug))
	if err != nil {
		t.Fatalf("read pool %s/%s: %v", version, slug, err)
	}
	return string(b)
}

func (fs *phpPoolApplyTestFS) apply(t *testing.T, version, slug string, additive bool) (any, error) {
	t.Helper()
	poolDir := filepath.Join(fs.phpRoot, version, "fpm", "pool.d")
	t.Setenv("JABALI_PHP_POOL_CONFIG_DIR", poolDir)
	username := slug
	if strings.Contains(slug, "-php") {
		username = strings.SplitN(slug, "-php", 2)[0]
	}
	p := phpPoolApplyParams{
		Username: username, PHPVersion: version, Slug: slug, Additive: additive,
		PmMode: "ondemand", PmMaxChildren: 5, ProcessIdleTimeoutSeconds: 60,
	}
	params, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return phpPoolApplyHandler(context.Background(), params)
}
