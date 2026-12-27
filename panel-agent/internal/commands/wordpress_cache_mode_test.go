package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// Writing or stripping the managed cache block keeps wp-config.php owner-only
// (0600), whatever mode the file had before.
func TestSetWPConfigCacheConstants_KeepsSecretFileOwnerOnly(t *testing.T) {
	body := "<?php\n/* That's all, stop editing! */\nrequire_once ABSPATH . 'wp-settings.php';\n"
	for _, start := range []os.FileMode{0o600, 0o640} {
		for _, enable := range []bool{true, false} {
			dir := t.TempDir()
			cfg := filepath.Join(dir, "wp-config.php")
			if err := os.WriteFile(cfg, []byte(body), start); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(cfg, start); err != nil { // WriteFile's mode is umask-masked
				t.Fatal(err)
			}
			if err := setWPConfigCacheConstants(dir, "/run/redis/redis.sock", 1, "u:1", "tok", "wp_u_1", enable, 0, false, 0, 0); err != nil {
				t.Fatalf("start %o enable=%v: %v", start, enable, err)
			}
			fi, err := os.Stat(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != 0o600 {
				t.Errorf("start %o enable=%v: wp-config.php mode = %o, want 600", start, enable, got)
			}
		}
	}
}
