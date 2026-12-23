package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestRestoreVhostAfterFailedTest covers the writeVhost recovery path when
// `nginx -t` rejects a newly-rendered vhost. The bug it guards against: the
// pre-fix code deleted both the config file and its sites-enabled symlink on
// every failure, so a domain whose new (bad) render was rejected went dark and
// stayed dark on the next reboot/reload, recurring every ~60s reconcile tick.
// The fix restores the last-good config instead, tearing down only a brand-new
// vhost that has no prior config to fall back to.
//
// The package TestMain stubs execCommandContext to a no-op `exit 0`, so the
// helper's re-validation `nginx -t` passes by default; the retest-fails case
// overrides it with a stub that exits 1.
func TestRestoreVhostAfterFailedTest(t *testing.T) {
	const goodContent = "server { listen 80; # last-good\n}\n"
	const badContent = "server { listen 80; bogus_directive;\n}\n"

	// setup materializes the on-disk state at the moment writeVhost's failure
	// branch runs: configPath holds the just-written BAD content, and the
	// symlink exists iff linked. It returns the two paths.
	setup := func(t *testing.T, linked bool) (configPath, enabledPath string) {
		t.Helper()
		base := t.TempDir()
		avail := filepath.Join(base, "sites-available")
		enabled := filepath.Join(base, "sites-enabled")
		if err := os.MkdirAll(avail, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(enabled, 0755); err != nil {
			t.Fatal(err)
		}
		configPath = filepath.Join(avail, "example.com.conf")
		enabledPath = filepath.Join(enabled, "example.com.conf")
		// The failed pass has already overwritten configPath with BAD content.
		if err := os.WriteFile(configPath, []byte(badContent), 0644); err != nil {
			t.Fatal(err)
		}
		if linked {
			if err := os.Symlink(configPath, enabledPath); err != nil {
				t.Fatal(err)
			}
		}
		return configPath, enabledPath
	}

	readFile := func(t *testing.T, p string) string {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		return string(b)
	}
	exists := func(p string) bool {
		_, err := os.Lstat(p)
		return err == nil
	}

	t.Run("prior good, linked, retest passes -> last-good restored", func(t *testing.T) {
		configPath, enabledPath := setup(t, true)

		kept := restoreVhostAfterFailedTest(context.Background(), configPath, enabledPath,
			[]byte(goodContent), true /*hadConfig*/, true /*linkedBefore*/)

		if !kept {
			t.Errorf("kept = false, want true (last-good should be restored)")
		}
		if got := readFile(t, configPath); got != goodContent {
			t.Errorf("config not restored to last-good:\n got %q\nwant %q", got, goodContent)
		}
		if !exists(enabledPath) {
			t.Errorf("sites-enabled symlink was removed; domain would go dark")
		}
	})

	t.Run("prior good, retest fails only while linked -> both removed", func(t *testing.T) {
		configPath, enabledPath := setup(t, true)

		// Force the restored config's re-validation to fail only while this
		// domain is linked (e.g. a referenced cert file has since vanished): the
		// domain is the cause, no safe state to hold -> remove both.
		prev := execCommandContext
		execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if _, err := os.Lstat(enabledPath); err == nil {
				return exec.CommandContext(ctx, "false")
			}
			return exec.CommandContext(ctx, "true")
		}
		t.Cleanup(func() { execCommandContext = prev })

		kept := restoreVhostAfterFailedTest(context.Background(), configPath, enabledPath,
			[]byte(goodContent), true, true)

		if kept {
			t.Errorf("kept = true, want false (retest failed -> nothing safe to keep)")
		}
		if exists(configPath) {
			t.Errorf("config left in place after retest failed")
		}
		if exists(enabledPath) {
			t.Errorf("symlink left in place after retest failed")
		}
	})

	t.Run("no prior config -> brand-new vhost removed", func(t *testing.T) {
		configPath, enabledPath := setup(t, true)

		kept := restoreVhostAfterFailedTest(context.Background(), configPath, enabledPath,
			nil, false /*hadConfig*/, false /*linkedBefore*/)

		if kept {
			t.Errorf("kept = true, want false (no last-good to restore)")
		}
		if exists(configPath) {
			t.Errorf("brand-new rejected vhost left on disk")
		}
		if exists(enabledPath) {
			t.Errorf("brand-new rejected symlink left on disk")
		}
	})

	t.Run("prior good, not linked before -> config restored, link removed", func(t *testing.T) {
		configPath, enabledPath := setup(t, true) // symlink present (writeVhost created it this pass)

		kept := restoreVhostAfterFailedTest(context.Background(), configPath, enabledPath,
			[]byte(goodContent), true /*hadConfig*/, false /*linkedBefore*/)

		if !kept {
			t.Errorf("kept = false, want true (last-good config restored)")
		}
		if got := readFile(t, configPath); got != goodContent {
			t.Errorf("config not restored to last-good:\n got %q\nwant %q", got, goodContent)
		}
		if exists(enabledPath) {
			t.Errorf("symlink kept though it was not linked before this pass")
		}
	})
}

// A failed re-test is only this domain's fault if the test passes without it.
// When nginx -t fails with or without the domain, the breakage is elsewhere:
// the domain's config and symlink must stay (and the function reports kept).
func TestRestoreVhostAfterFailedTest_BrokenElsewhere_KeepsVhost(t *testing.T) {
	const goodContent = "server { listen 80; # last-good\n}\n"
	for _, linkedBefore := range []bool{true, false} {
		base := t.TempDir()
		configPath := filepath.Join(base, "example.com.conf")
		enabledPath := filepath.Join(base, "example.com.link")
		if err := os.WriteFile(configPath, []byte("bad\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(configPath, enabledPath); err != nil {
			t.Fatal(err)
		}
		prev := execCommandContext
		execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "false") // fails with and without the domain
		}
		kept := restoreVhostAfterFailedTest(context.Background(), configPath, enabledPath, []byte(goodContent), true, linkedBefore)
		execCommandContext = prev

		if !kept {
			t.Errorf("linkedBefore=%v: kept = false though the failure is not this domain's", linkedBefore)
		}
		if b, err := os.ReadFile(configPath); err != nil || string(b) != goodContent {
			t.Errorf("linkedBefore=%v: config not kept as last-good: %q %v", linkedBefore, b, err)
		}
		_, lerr := os.Lstat(enabledPath)
		if linkedBefore && lerr != nil {
			t.Errorf("symlink removed though it existed before: %v", lerr)
		}
		if !linkedBefore && lerr == nil {
			t.Errorf("symlink present though it was not linked before")
		}
	}
}

// The domain IS the cause when nginx -t fails only while it is linked: the
// removal of both files still happens.
func TestRestoreVhostAfterFailedTest_FailsOnlyWhileLinked_Removes(t *testing.T) {
	base := t.TempDir()
	configPath := filepath.Join(base, "example.com.conf")
	enabledPath := filepath.Join(base, "example.com.link")
	if err := os.WriteFile(configPath, []byte("bad\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(configPath, enabledPath); err != nil {
		t.Fatal(err)
	}
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if _, err := os.Lstat(enabledPath); err == nil {
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })

	if kept := restoreVhostAfterFailedTest(context.Background(), configPath, enabledPath, []byte("good\n"), true, true); kept {
		t.Error("kept = true though the domain is the cause")
	}
	if _, err := os.Lstat(configPath); err == nil {
		t.Error("config left in place")
	}
	if _, err := os.Lstat(enabledPath); err == nil {
		t.Error("symlink left in place")
	}
}
