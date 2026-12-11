package commands

import (
	"context"
	"crypto/md5" // #nosec G501 -- WordPress.org's core checksums are md5
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func md5hex(s string) string    { h := md5.Sum([]byte(s)); return hex.EncodeToString(h[:]) } // #nosec G401
func sha256hex(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// wpSite lays out a small WordPress install in a temp home and returns its path.
func wpSite(t *testing.T, files map[string]string) string {
	t.Helper()
	home := useTenantHomeRoot(t, "tu")
	root := filepath.Join(home, "domains", "example.com", "public_html")
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func callWP(t *testing.T, h func(context.Context, json.RawMessage) (any, error), params any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return h(context.Background(), raw)
}

func findings(list []agentwire.WPIntegrityFinding) map[string]string {
	out := map[string]string{}
	for _, f := range list {
		out[f.Path] = f.Issue
	}
	return out
}

const versionPHP = "<?php\n$wp_version = '7.2';\n$wp_db_version = 60000;\n"

func TestWPIntegrityInventory(t *testing.T) {
	root := wpSite(t, map[string]string{
		"wp-includes/version.php":                versionPHP + "$wp_local_package = 'de_DE';\n",
		"wp-content/plugins/akismet/akismet.php": "<?php\n/*\nPlugin Name: Akismet\nVersion: 5.7.2\n*/\n",
		"wp-content/plugins/akismet/class.php":   "<?php\n",
		"wp-content/plugins/other/readme.txt":    "x",
		"wp-content/plugins/other/main.php":      "<?php\n/**\n * Plugin Name: Other\n * Version:           1.3.3\n */\n",
		"wp-content/plugins/hello.php":           "<?php\n",
		"wp-content/plugins/index.php":           "<?php\n",
		"wp-content/plugins/notes.txt":           "x",
		"wp-content/mu-plugins/loader.php":       "<?php\n",
		"wp-content/object-cache.php":            "<?php\n",
		"wp-content/index.php":                   "<?php\n",
		"wp-content/themes/twentyx/style.css":    "x",
	})
	got, err := callWP(t, wpIntegrityInventoryHandler, agentwire.WPIntegrityInventoryParams{InstallPath: root, OSUser: "tu"})
	if err != nil {
		t.Fatal(err)
	}
	inv := got.(agentwire.WPIntegrityInventory)
	want := agentwire.WPIntegrityInventory{
		Version: "7.2", Locale: "de_DE",
		Plugins:     []agentwire.WPIntegrityPlugin{{Slug: "akismet", Version: "5.7.2"}, {Slug: "other", Version: "1.3.3"}},
		MUPlugins:   []string{"loader.php"},
		DropIns:     []string{"index.php", "object-cache.php"},
		PluginFiles: []string{"hello.php", "index.php"},
		Themes:      []string{"twentyx"},
	}
	if !reflect.DeepEqual(inv, want) {
		t.Errorf("inventory\n got %+v\nwant %+v", inv, want)
	}
}

func TestWPIntegrityInventory_NotWordPress(t *testing.T) {
	root := wpSite(t, map[string]string{"index.html": "x"})
	if _, err := callWP(t, wpIntegrityInventoryHandler, agentwire.WPIntegrityInventoryParams{InstallPath: root, OSUser: "tu"}); err == nil {
		t.Fatal("an install without version.php must fail")
	}
}

// The install must be in os_user's home: a request for another account's
// files, or a path that leaves the home, is refused before anything is read.
func TestWPIntegrity_RefusesForeignPaths(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-includes/version.php": versionPHP})
	for _, p := range []agentwire.WPIntegrityInventoryParams{
		{InstallPath: root, OSUser: "other"},
		{InstallPath: filepath.Join(root, "..", "..", "..", ".."), OSUser: "tu"},
		{InstallPath: "relative/path", OSUser: "tu"},
		{InstallPath: "/etc", OSUser: "tu"},
		{InstallPath: root, OSUser: "../tu"},
	} {
		if _, err := callWP(t, wpIntegrityInventoryHandler, p); err == nil {
			t.Errorf("inventory accepted %+v", p)
		}
		if _, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: p.InstallPath, OSUser: p.OSUser}); err == nil {
			t.Errorf("compare accepted %+v", p)
		}
	}
}

func TestWPIntegrityCompare_Core(t *testing.T) {
	root := wpSite(t, map[string]string{
		"wp-includes/version.php":   versionPHP,
		"wp-includes/a.php":         "<?php // a\n",
		"wp-includes/shell.php":     "<?php eval($_POST[1]);\n",
		"wp-includes/css/x.ico":     "<?php /* hidden */\n",
		"wp-admin/b.php":            "<?php // b, injected\n",
		"index.php":                 "<?php // index\n",
		"wp-config.php":             "<?php // the site's own\n",
		"google123.html":            "verify",
		"x.php":                     "<?php // dropped\n",
		"wp-content/plugins/z.php":  "<?php\n",
		"wp-content/uploads/up.php": "<?php\n",
	})
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "wp-includes", "link.php")); err != nil {
		t.Fatal(err)
	}
	core := map[string]string{
		"wp-includes/version.php":  md5hex(versionPHP),
		"wp-includes/a.php":        md5hex("<?php // a\n"),
		"wp-includes/link.php":     md5hex("anything"),
		"wp-admin/b.php":           md5hex("<?php // b\n"),
		"wp-admin/missing.php":     md5hex("x"),
		"index.php":                md5hex("<?php // index\n"),
		"wp-content/plugins/z.php": md5hex("not compared"),
		"../outside.php":           md5hex("never read"),
	}
	got, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: root, OSUser: "tu", Core: core})
	if err != nil {
		t.Fatal(err)
	}
	rep := got.(agentwire.WPIntegrityReport)
	want := map[string]string{
		"wp-admin/b.php":        agentwire.WPIssueModified,
		"wp-admin/missing.php":  agentwire.WPIssueMissing,
		"wp-includes/link.php":  agentwire.WPIssueNotRegular,
		"wp-includes/shell.php": agentwire.WPIssueUnexpected,
		"wp-includes/css/x.ico": agentwire.WPIssueUnexpected,
		"x.php":                 agentwire.WPIssueUnexpected,
	}
	if g := findings(rep.Core); !reflect.DeepEqual(g, want) {
		t.Errorf("core findings\n got %v\nwant %v", g, want)
	}
	if rep.CoreChecked != 6 {
		t.Errorf("core_checked = %d, want 6 (wp-content and unsafe paths are not compared)", rep.CoreChecked)
	}
}

// A localized build adds a $wp_local_package line to version.php. With the
// en_US list as fallback that line is ignored; without the fallback it counts.
func TestWPIntegrityCompare_LocaleFallback(t *testing.T) {
	core := map[string]string{"wp-includes/version.php": md5hex(versionPHP)}
	for name, tc := range map[string]struct {
		file  string
		clean bool // matches en_US once the language line is ignored
	}{
		// What a localized build appends (diff of de_DE 7.2 against en_US).
		"blank line and language line": {versionPHP + "\n$wp_local_package = 'he_IL';\n", true},
		"language line only":           {versionPHP + "$wp_local_package = 'he_IL';\n", true},
		"no final newline":             {versionPHP + "\n$wp_local_package = 'he_IL';", true},
		"code after the language line": {versionPHP + "\n$wp_local_package = 'he_IL'; eval($_GET['x']);\n", false},
		"code on the blank line":       {versionPHP + "eval($_GET['x']);\n$wp_local_package = 'he_IL';\n", false},
	} {
		root := wpSite(t, map[string]string{"wp-includes/version.php": tc.file})
		for _, fallback := range []bool{true, false} {
			got, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{
				InstallPath: root, OSUser: "tu", Core: core, CoreLocaleFallback: fallback})
			if err != nil {
				t.Fatal(err)
			}
			modified := findings(got.(agentwire.WPIntegrityReport).Core)["wp-includes/version.php"] == agentwire.WPIssueModified
			if want := !(fallback && tc.clean); modified != want {
				t.Errorf("%s, fallback %v: modified = %v, want %v", name, fallback, modified, want)
			}
		}
	}
}

func TestWPIntegrityCompare_Plugin(t *testing.T) {
	root := wpSite(t, map[string]string{
		"wp-includes/version.php":                    versionPHP,
		"wp-content/plugins/akismet/akismet.php":     "<?php // main\n",
		"wp-content/plugins/akismet/readme.txt":      "readme v2",
		"wp-content/plugins/akismet/views/a.php":     "<?php // injected\n",
		"wp-content/plugins/akismet/cache/x.json":    "{}",
		"wp-content/plugins/akismet/views/shell.php": "<?php system($_GET[1]);\n",
		"wp-content/plugins/premium/p.php":           "<?php\n",
	})
	plugins := map[string]map[string][]string{
		"akismet": {
			"akismet.php": {sha256hex("<?php // main\n")},
			"readme.txt":  {sha256hex("readme v1"), sha256hex("readme v2")},
			"views/a.php": {sha256hex("<?php // a\n")},
			"missing.php": {sha256hex("x")},
			"../../x.php": {sha256hex("never read")},
		},
	}
	got, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: root, OSUser: "tu", Plugins: plugins})
	if err != nil {
		t.Fatal(err)
	}
	rep := got.(agentwire.WPIntegrityReport)
	if len(rep.Core) != 0 || rep.CoreChecked != 0 {
		t.Errorf("no core list: core must be skipped, got %+v", rep.Core)
	}
	if len(rep.Plugins) != 1 || rep.Plugins[0].Slug != "akismet" {
		t.Fatalf("plugins = %+v, want akismet only", rep.Plugins)
	}
	want := map[string]string{
		"views/a.php":     agentwire.WPIssueModified,
		"missing.php":     agentwire.WPIssueMissing,
		"views/shell.php": agentwire.WPIssueUnexpected,
	}
	if g := findings(rep.Plugins[0].Findings); !reflect.DeepEqual(g, want) {
		t.Errorf("plugin findings\n got %v\nwant %v (a cache file the plugin wrote is not reported)", g, want)
	}
	if rep.Plugins[0].Checked != 4 {
		t.Errorf("checked = %d, want 4", rep.Plugins[0].Checked)
	}
	if _, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: root, OSUser: "tu",
		Plugins: map[string]map[string][]string{"../../etc": {}}}); err == nil {
		t.Error("a slug that leaves the plugins folder must be refused")
	}
}

// jabali-cache is staged from Jabali's own copy, not from WordPress.org.
func TestWPIntegrityCompare_BundledCachePlugin(t *testing.T) {
	bundle := t.TempDir()
	for rel, body := range map[string]string{"jabali-cache.php": "<?php // jc\n", "includes/object-cache.php": "<?php // oc\n", "tests/test-lib.php": "<?php // t\n"} {
		p := filepath.Join(bundle, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prev := bundledCachePluginSrc
	bundledCachePluginSrc = bundle
	t.Cleanup(func() { bundledCachePluginSrc = prev })
	root := wpSite(t, map[string]string{
		"wp-includes/version.php":                                   versionPHP,
		"wp-content/plugins/jabali-cache/jabali-cache.php":          "<?php // jc\n",
		"wp-content/plugins/jabali-cache/includes/object-cache.php": "<?php // oc, changed\n",
		// Releases before cachePluginShipped staged the bundle's tests; sites
		// never get them now, so a copy left on a site is reported.
		"wp-content/plugins/jabali-cache/tests/test-lib.php": "<?php // t\n",
	})
	got, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: root, OSUser: "tu", Bundled: []string{"jabali-cache", "other"}})
	if err != nil {
		t.Fatal(err)
	}
	rep := got.(agentwire.WPIntegrityReport)
	if len(rep.Plugins) != 1 {
		t.Fatalf("plugins = %+v, want jabali-cache only", rep.Plugins)
	}
	if g := findings(rep.Plugins[0].Findings); !reflect.DeepEqual(g, map[string]string{"includes/object-cache.php": agentwire.WPIssueModified, "tests/test-lib.php": agentwire.WPIssueUnexpected}) {
		t.Errorf("jabali-cache findings = %v", g)
	}
}

func TestWPIntegrityCompare_FindingsCapped(t *testing.T) {
	files := map[string]string{"wp-includes/version.php": versionPHP}
	for i := 0; i < wpIntegrityMaxCoreFindings+20; i++ {
		files[filepath.Join("wp-includes", "x", hex.EncodeToString([]byte{byte(i >> 8), byte(i)})+".php")] = "<?php\n"
	}
	root := wpSite(t, files)
	got, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: root, OSUser: "tu",
		Core: map[string]string{"wp-includes/version.php": md5hex(versionPHP)}})
	if err != nil {
		t.Fatal(err)
	}
	rep := got.(agentwire.WPIntegrityReport)
	if len(rep.Core) != wpIntegrityMaxCoreFindings || !rep.Truncated {
		t.Errorf("findings = %d truncated = %v, want %d and true", len(rep.Core), rep.Truncated, wpIntegrityMaxCoreFindings)
	}
	paths := make([]string, 0, len(rep.Core))
	for _, f := range rep.Core {
		paths = append(paths, f.Path)
	}
	if !sort.StringsAreSorted(paths) {
		t.Error("findings should come in a stable order")
	}
}

// A sparse file costs the tenant no disk but the agent a full read, so bytes
// hashed are budgeted per call, by apparent size, before reading.
func TestWPIntegrityCompare_ByteBudget(t *testing.T) {
	root := wpSite(t, map[string]string{"a.php": "12345", "b.php": ""})
	if err := os.Truncate(filepath.Join(root, "b.php"), 60<<20); err != nil {
		t.Fatal(err)
	}
	scope, err := tenantScope(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"a.php": {md5hex("12345")}, "b.php": {md5hex("x")}}
	newFound := func() *wpFindings { return &wpFindings{max: 10, truncated: new(bool)} }

	_, _, err = wpCompareFiles(context.Background(), scope, root, want, md5.New, newFound(), &wpBudget{files: 10, bytes: 1 << 20}, nil)
	if !errors.Is(err, errWPTooMuchData) {
		t.Fatalf("60 MiB against a 1 MiB budget: err = %v, want errWPTooMuchData", err)
	}

	found := newFound()
	checked, _, err := wpCompareFiles(context.Background(), scope, root, want, md5.New, found, &wpBudget{files: 10, bytes: wpIntegrityMaxBytes}, nil)
	if err != nil || checked != 2 || findings(found.list)["b.php"] != agentwire.WPIssueModified {
		t.Fatalf("within budget: checked %d, findings %v, err %v", checked, found.list, err)
	}
}

// The panel passes what is left of the check's budget; the agent reports
// what it hashed, and refuses a call that would go over.
func TestWPIntegrityCompare_MaxBytesAndHashed(t *testing.T) {
	body := strings.Repeat("x", 100)
	root := wpSite(t, map[string]string{"index.php": body, "wp-includes/version.php": versionPHP})
	core := map[string]string{"index.php": md5hex(body)}

	out, err := callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: root, OSUser: "tu", Core: core})
	if err != nil {
		t.Fatal(err)
	}
	if rep := out.(agentwire.WPIntegrityReport); rep.Hashed != 100 || rep.CoreChecked != 1 {
		t.Errorf("hashed %d bytes, checked %d; want 100, 1", rep.Hashed, rep.CoreChecked)
	}

	_, err = callWP(t, wpIntegrityCompareHandler, agentwire.WPIntegrityCompareParams{InstallPath: root, OSUser: "tu", Core: core, MaxBytes: 50})
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition {
		t.Errorf("100 bytes against max_bytes 50: err = %v, want FailedPrecondition", err)
	}
}
