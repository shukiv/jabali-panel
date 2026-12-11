package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// stubAdminQuery replaces execCommand with one that records each call and
// prints a login, so a test can tell whether the admin lookup ran.
func stubAdminQuery(t *testing.T) *[][]string {
	t.Helper()
	orig := execCommand
	var calls [][]string
	execCommand = func(name string, args ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, args...))
		return exec.Command("echo", "siteadmin")
	}
	t.Cleanup(func() { execCommand = orig })
	return &calls
}

func wpConfigFor(dbName string) []byte {
	return []byte("<?php\ndefine('DB_NAME', '" + dbName + "');\n$table_prefix = 'wp_';\n")
}

func writeWPConfig(t *testing.T, docroot, dbName string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(docroot, "wp-config.php"), wpConfigFor(dbName), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A wp-config.php that links to a file outside the home is not read.
func TestDetectWPAdmin_LinkedConfigOutsideHomeNotRead(t *testing.T) {
	calls := stubAdminQuery(t)
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	outside := filepath.Join(t.TempDir(), "wp-config.php")
	if err := os.WriteFile(outside, wpConfigFor("tu_wp"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(docroot, "wp-config.php")); err != nil {
		t.Fatal(err)
	}
	if got := detectWPAdmin(docroot); got != "" || len(*calls) != 0 {
		t.Fatalf("got %q after %d queries; want no read and no query", got, len(*calls))
	}
}

// Only the account's own databases are looked up.
func TestDetectWPAdmin_OtherAccountDatabaseNotQueried(t *testing.T) {
	for _, dbName := range []string{"other_wp", "tuwp", "tu_", "TU_wp", "tu_Wp"} {
		t.Run(dbName, func(t *testing.T) {
			calls := stubAdminQuery(t)
			home := useTenantHomeRoot(t, "tu")
			docroot := filepath.Join(home, "domains", "example.com", "public_html")
			writeWPConfig(t, docroot, dbName)
			if got := detectWPAdmin(docroot); got != "" || len(*calls) != 0 {
				t.Fatalf("got %q after %d queries; want no query", got, len(*calls))
			}
		})
	}
}

// Account names may contain '_', so "tu_x_wp" can belong to "tu" or to
// "tu_x". When another account's name also prefixes the database name, the
// owner is not certain and nothing is looked up.
func TestDetectWPAdmin_SharedNamePrefixNotQueried(t *testing.T) {
	for _, account := range []string{"tu", "tu_x"} {
		t.Run(account, func(t *testing.T) {
			calls := stubAdminQuery(t)
			home := useTenantHomeRoot(t, account)
			for _, other := range []string{"tu", "tu_x"} {
				if err := os.MkdirAll(filepath.Join(tenantHomeRoot, other), 0o750); err != nil {
					t.Fatal(err)
				}
			}
			docroot := filepath.Join(home, "domains", "example.com", "public_html")
			writeWPConfig(t, docroot, "tu_x_wp")
			if got := detectWPAdmin(docroot); got != "" || len(*calls) != 0 {
				t.Fatalf("got %q after %d queries; want no query", got, len(*calls))
			}
		})
	}
}

// The account's own database is still looked up.
func TestDetectWPAdmin_OwnDatabaseQueried(t *testing.T) {
	calls := stubAdminQuery(t)
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	writeWPConfig(t, docroot, "tu_wp")
	if got := detectWPAdmin(docroot); got != "siteadmin" {
		t.Fatalf("got %q, want siteadmin", got)
	}
	if len(*calls) != 1 || !strings.Contains(strings.Join((*calls)[0], " "), "FROM `tu_wp`.`wp_users`") {
		t.Fatalf("calls = %q", *calls)
	}
}
