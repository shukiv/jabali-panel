package cronvalidate

import (
	"os"
	"path/filepath"
	"testing"
)

// GH #2685: a PHP cron script may live anywhere inside the account (home or a
// docroot), the same boundary python/node/shell use (GH #1435). Before, php
// alone was docroot-only, so `php8.6 /home/u/domains/x/bin/page.php` failed
// with bad_path_arg. wp-cli's --path stays docroot-only.

func TestPHP_AcceptsScriptUnderHome(t *testing.T) {
	cases := []string{
		"php8.6 /home/u/domains/x/bin/page.php", // the reporter's case
		"php /home/u/domains/x/bin/page.php arg1",
		"/usr/bin/php /home/u/scripts/job.php",
		"php -dmemory_limit=512M /home/u/scripts/job.php",
		"php /home/u/domains/x/public_html/cron.php", // docroot still allowed
	}
	for _, raw := range cases {
		if _, err := pnValidate(t, raw); err != nil {
			t.Errorf("expected accept, got %v for %q", err, raw)
		}
	}
}

func TestPHP_RejectsOutsideAccount(t *testing.T) {
	cases := map[string]string{
		"other account":    "php /home/other/domains/x/bin/page.php",
		"prefix attack":    "php /home/uu/x.php",
		"traversal":        "php /home/u/../other/x.php",
		"system file":      "php /etc/x.php",
		"inline code":      "php -r phpinfo();",
		"wrong extension":  "php /home/u/scripts/job.sh",
		"relative":         "php scripts/job.php",
		"wp path not root": "php8.3 /usr/local/bin/wp --path=/home/u/scripts cron event run",
	}
	for name, raw := range cases {
		if _, err := pnValidate(t, raw); err == nil {
			t.Errorf("%s: expected reject, accepted %q", name, raw)
		}
	}
}

func TestPHP_NoHomeStaysDocrootOnly(t *testing.T) {
	if _, err := ValidateCommand("php /home/u/scripts/job.php", []string{pnDocroot}, ""); err == nil {
		t.Fatal("with no resolved home, a script outside the docroots must be rejected")
	}
}

func TestPHP_RejectsSymlinkOutOfHome(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home", "u")
	outside := filepath.Join(base, "home", "other")
	for _, d := range []string{home, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(outside, "secret.php")
	if err := os.WriteFile(target, []byte("<?php\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "link.php")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateCommand("php "+link, nil, home); err == nil {
		t.Fatalf("symlink from the home to another account was accepted: %s", link)
	}
	real := filepath.Join(home, "real.php")
	if err := os.WriteFile(real, []byte("<?php\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateCommand("php "+real, nil, home); err != nil {
		t.Fatalf("a real file under the home was rejected: %v", err)
	}
}
