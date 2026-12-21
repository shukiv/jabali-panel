package commands

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

	scope, err := tenantScope(home)
	if err != nil {
		t.Fatal(err)
	}
	hit := detectAt(scope, "example.com", "", docroot)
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

func scanTestHome(t *testing.T, home string) []appScanHit {
	t.Helper()
	scope, err := tenantScope(home)
	if err != nil {
		t.Fatal(err)
	}
	return scanApps(scope, filepath.Join(home, "domains"))
}

func TestAppScan_SkipsLinkedDocroot(t *testing.T) {
	home := useTenantHomeRoot(t, "tu")
	other := filepath.Join(tenantHomeRoot, "other", "domains", "example.org", "public_html")
	mustWrite(t, filepath.Join(other, "wp-load.php"), "")
	mustSymlink(t, other, filepath.Join(home, "domains", "a", "public_html"))

	// A relative link within the same home must also be skipped.
	mustWrite(t, filepath.Join(home, "site", "wp-load.php"), "")
	mustSymlink(t, "../../site", filepath.Join(home, "domains", "b", "public_html"))
	if hits := scanTestHome(t, home); len(hits) != 0 {
		t.Fatalf("linked docroots produced hits: %+v", hits)
	}
}

func TestAppScan_SkipsLinkedSubdirectories(t *testing.T) {
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	other := filepath.Join(tenantHomeRoot, "other", "blog")
	mustWrite(t, filepath.Join(other, "wp-load.php"), "")
	mustSymlink(t, other, filepath.Join(docroot, "blog"))
	mustWrite(t, filepath.Join(home, "site", "wp-load.php"), "")
	mustSymlink(t, "../../../site", filepath.Join(docroot, "local"))
	if hits := scanTestHome(t, home); len(hits) != 0 {
		t.Fatalf("linked subdirectories produced hits: %+v", hits)
	}
}

func TestAppScan_SkipsLinkedWordPressFiles(t *testing.T) {
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	for _, name := range []string{"wp-config.php", "wp-load.php"} {
		other := filepath.Join(tenantHomeRoot, "other", name)
		mustWrite(t, other, "")
		mustSymlink(t, other, filepath.Join(docroot, name))
	}
	if hits := scanTestHome(t, home); len(hits) != 0 {
		t.Fatalf("linked signature files produced hits: %+v", hits)
	}
}

func TestAppScan_SignatureKinds(t *testing.T) {
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	mustWrite(t, filepath.Join(docroot, "wp-load.php", "index.php"), "")
	mustWrite(t, filepath.Join(docroot, "configuration.php"), "")
	mustWrite(t, filepath.Join(docroot, "libraries", "src"), "")
	if hits := scanTestHome(t, home); len(hits) != 0 {
		t.Fatalf("wrong signature types produced hits: %+v", hits)
	}
}

func TestAppScan_SkipsLinkedSignatureParent(t *testing.T) {
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	other := filepath.Join(tenantHomeRoot, "other", "libraries")
	mustWrite(t, filepath.Join(docroot, "configuration.php"), "")
	mustWrite(t, filepath.Join(other, "src", "Version.php"), "")
	mustSymlink(t, other, filepath.Join(docroot, "libraries"))
	if hits := scanTestHome(t, home); len(hits) != 0 {
		t.Fatalf("linked libraries produced hits: %+v", hits)
	}
}

func TestAppScan_WordPressAndJoomlaVersions(t *testing.T) {
	home := useTenantHomeRoot(t, "tu")
	docroot := filepath.Join(home, "domains", "example.com", "public_html")
	mustWrite(t, filepath.Join(docroot, "wp-load.php"), "")
	mustWrite(t, filepath.Join(docroot, "wp-includes", "version.php"), wpVersionLine)
	mustWrite(t, filepath.Join(docroot, "portal", "configuration.php"), "")
	mustWrite(t, filepath.Join(docroot, "portal", "libraries", "src", "Version.php"),
		"<?php const MAJOR_VERSION = 4; const MINOR_VERSION = 3; const PATCH_VERSION = 2;")
	mustWrite(t, filepath.Join(docroot, ".hidden", "wp-load.php"), "")
	mustSymlink(t, "example.com", filepath.Join(home, "domains", "alias"))

	want := []appScanHit{
		{Domain: "example.com", AppType: "wordpress", Version: "6.5.2"},
		{Domain: "example.com", Subdirectory: "portal", AppType: "joomla", Version: "4.3.2"},
	}
	if hits := scanTestHome(t, home); !slices.Equal(hits, want) {
		t.Fatalf("hits = %+v, want %+v", hits, want)
	}
}
