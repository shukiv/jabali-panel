package commands

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A WordPress docroot is found as WordPress without a database lookup: the
// hit carries no admin name, and the panel's fallback fills it in.
func TestAppScan_WordPressFoundWithoutDatabaseLookup(t *testing.T) {
	orig := execCommand
	var calls []string
	execCommand = func(name string, args ...string) *exec.Cmd {
		calls = append(calls, name)
		return exec.Command("echo", "siteadmin")
	}
	t.Cleanup(func() { execCommand = orig })

	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	cfg := "<?php\ndefine('DB_NAME', 'tu_wp');\n$table_prefix = 'wp_';\n"
	if err := os.WriteFile(filepath.Join(docroot, "wp-config.php"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	hit := detectAt("example.com", "", docroot)
	if hit == nil || hit.AppType != "wordpress" {
		t.Fatalf("hit = %+v, want a wordpress hit", hit)
	}
	for _, name := range calls {
		if name == "mysql" {
			t.Errorf("scan ran mysql; want no database lookup")
		}
	}
	b, err := json.Marshal(hit)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "admin_username") {
		t.Errorf("hit = %s, want no admin_username", b)
	}
}
