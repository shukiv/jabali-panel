package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// wordpress_cache_ship_test.go — a site gets only the plugin's release files,
// never the tests and scripts that sit beside them in the plugin's source
// folder.

// devBundle adds the source folder's dev-only files to the fake bundle.
func devBundle(t *testing.T) {
	t.Helper()
	for _, rel := range []string{"tests/test-lib.php", "bin/svn-deploy.sh", ".wordpress-org/icon.png", "README.md", "config-sample.php", ".distignore"} {
		writeFile(t, filepath.Join(bundledCachePluginSrc, filepath.FromSlash(rel)))
	}
	writeFile(t, filepath.Join(bundledCachePluginSrc, "readme.txt"))
}

func TestStageBundledCachePlugin_StagesOnlyTheReleaseFiles(t *testing.T) {
	_, site := stageEnv(t)
	devBundle(t)

	if err := stageBundledCachePlugin(context.Background(), site, "bob"); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(site, "wp-content", "plugins", "jabali-cache")
	for _, rel := range []string{"jabali-cache.php", "readme.txt", "includes/object-cache.php"} {
		if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(rel))); err != nil {
			t.Errorf("release file %s not staged: %v", rel, err)
		}
	}
	for _, name := range cachePluginDevOnly {
		if _, err := os.Lstat(filepath.Join(dest, name)); !os.IsNotExist(err) {
			t.Errorf("dev-only %s staged into the site (err=%v)", name, err)
		}
	}
}

// Every entry of the real source folder is either shipped or dev-only, so a
// new folder there can't reach sites, or be left on them, unnoticed. What the
// WordPress.org build leaves out (.distignore) is never shipped.
func TestCachePluginFileLists_CoverTheSourceFolder(t *testing.T) {
	src := filepath.Join("..", "..", "..", "wp-plugins", "jabali-cache")
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		shipped, dev := slices.Contains(cachePluginShipped, e.Name()), slices.Contains(cachePluginDevOnly, e.Name())
		if shipped == dev {
			t.Errorf("%s: shipped=%v dev-only=%v, want exactly one; add it to cachePluginShipped or cachePluginDevOnly", e.Name(), shipped, dev)
		}
	}
	f, err := os.Open(filepath.Join(src, ".distignore"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if name := strings.TrimPrefix(line, "/"); slices.Contains(cachePluginShipped, name) {
			t.Errorf(".distignore leaves out %s, but sites get it", name)
		}
	}
	// svn-deploy.sh leaves these out of the WordPress.org build as well.
	for _, name := range []string{"bin", ".wordpress-org"} {
		if !slices.Contains(cachePluginDevOnly, name) {
			t.Errorf("%s is not dev-only", name)
		}
	}
}

func stripCall(t *testing.T, site, osUser string) (wordpressCachePluginStripResult, error) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"install_path": site, "os_user": osUser})
	out, err := wordpressCachePluginStripHandler(context.Background(), raw)
	if err != nil {
		return wordpressCachePluginStripResult{}, err
	}
	return out.(wordpressCachePluginStripResult), nil
}

func TestCachePluginStrip_RemovesDevFilesAndKeepsTheRest(t *testing.T) {
	_, site := stageEnv(t)
	dest := filepath.Join(site, "wp-content", "plugins", "jabali-cache")
	for _, rel := range []string{"jabali-cache.php", "includes/object-cache.php", "tests/test-lib.php", "bin/svn-deploy.sh", "README.md", "config-sample.php", ".distignore"} {
		writeFile(t, filepath.Join(dest, filepath.FromSlash(rel)))
	}

	res, err := stripCall(t, site, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"tests", "bin", "README.md", "config-sample.php", ".distignore"}; !reflect.DeepEqual(res.Removed, want) {
		t.Errorf("removed = %v, want %v", res.Removed, want)
	}
	for _, rel := range []string{"jabali-cache.php", "includes/object-cache.php", "old.php"} {
		if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(rel))); err != nil {
			t.Errorf("%s was removed: %v", rel, err)
		}
	}
	for _, name := range cachePluginDevOnly {
		if _, err := os.Lstat(filepath.Join(dest, name)); !os.IsNotExist(err) {
			t.Errorf("%s still there (err=%v)", name, err)
		}
	}

	again, err := stripCall(t, site, "bob")
	if err != nil || len(again.Removed) != 0 {
		t.Errorf("second strip = %+v, %v; want nothing removed", again, err)
	}
}

func TestCachePluginStrip_LeavesASiteWithoutThePlugin(t *testing.T) {
	_, site := stageEnv(t)
	if err := os.RemoveAll(filepath.Join(site, "wp-content", "plugins", "jabali-cache")); err != nil {
		t.Fatal(err)
	}
	res, err := stripCall(t, site, "bob")
	if err != nil || len(res.Removed) != 0 || res.Detail == "" {
		t.Errorf("strip = %+v, %v; want a no-op with a detail", res, err)
	}
	if _, err := os.Lstat(filepath.Join(site, "wp-content", "plugins", "jabali-cache")); !os.IsNotExist(err) {
		t.Errorf("strip created the plugin folder (err=%v)", err)
	}
}

func TestCachePluginStrip_DoesNotFollowALinkedPluginDir(t *testing.T) {
	_, site := stageEnv(t)
	other := otherTree(t)
	writeFile(t, filepath.Join(other, "jabali-cache", "tests", "keep.php"))
	dest := filepath.Join(site, "wp-content", "plugins", "jabali-cache")
	if err := os.RemoveAll(dest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "jabali-cache"), dest); err != nil {
		t.Fatal(err)
	}

	res, err := stripCall(t, site, "bob")
	if err != nil || len(res.Removed) != 0 {
		t.Errorf("strip = %+v, %v; want a no-op", res, err)
	}
	if _, err := os.Stat(filepath.Join(other, "jabali-cache", "tests", "keep.php")); err != nil {
		t.Errorf("the linked tree's tests folder was removed: %v", err)
	}
}

func TestCachePluginStrip_RefusesAnotherAccountsSite(t *testing.T) {
	homes, _ := stageEnv(t)
	alice := filepath.Join(homes, "alice", "domains", "a.example", "public_html")
	keep := filepath.Join(alice, "wp-content", "plugins", "jabali-cache", "tests", "keep.php")
	writeFile(t, keep)

	for _, c := range []struct{ site, user string }{{alice, "bob"}, {alice, "bob/../alice"}, {alice, ""}, {"/etc", "alice"}} {
		if _, err := stripCall(t, c.site, c.user); err == nil {
			t.Errorf("strip of %s as %q accepted", c.site, c.user)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("alice's file was removed: %v", err)
	}
}

// A refresh says when it removed the plugin's dev files, so the panel can
// purge the site's page cache once; the next refresh has nothing to report.
func TestRefreshBundledCachePlugin_ReportsRemovedDevFiles(t *testing.T) {
	_, site := stageEnv(t)
	writeFile(t, filepath.Join(site, "wp-content", "plugins", "jabali-cache", "tests", "test-lib.php"))

	res, err := refreshBundledCachePlugin(context.Background(), site, "bob")
	if err != nil || !res.Refreshed || !res.DevFilesRemoved {
		t.Fatalf("first refresh = %+v, %v; want refreshed with dev_files_removed", res, err)
	}
	res, err = refreshBundledCachePlugin(context.Background(), site, "bob")
	if err != nil || !res.Refreshed || res.DevFilesRemoved {
		t.Errorf("second refresh = %+v, %v; want refreshed, nothing removed", res, err)
	}
}

// On the WordPress.org channel `plugin install --force` replaces the whole
// folder; a site that still had the bundle's dev files reports them, so the
// panel purges its page cache too.
func TestCachePluginRefresh_WordPressOrgChannelReportsRemovedDevFiles(t *testing.T) {
	_, site := stageEnv(t)
	t.Setenv("JABALI_WP_CACHE_SOURCE", "wordpress-org")
	captureExec(t)
	writeFile(t, filepath.Join(site, "wp-content", "plugins", "jabali-cache", "tests", "test-lib.php"))

	raw, _ := json.Marshal(wordpressCachePluginRefreshParams{InstallPath: site, OSUser: "bob"})
	out, err := wordpressCachePluginRefreshHandler(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if res := out.(wordpressCachePluginRefreshResult); !res.Refreshed || !res.DevFilesRemoved {
		t.Errorf("result = %+v, want refreshed with dev_files_removed", res)
	}
}
