package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wordpress_cache_isolation_test.go — cache enable/disable loads only the cache
// plugin, and a failed enable rolls back what it left behind.

type wpFake struct {
	calls   [][]string
	active  string            // output of "plugin list"
	listErr error             // "plugin list" fails
	fail    map[string]string // "jabali-cache enable" -> error text
}

func (f *wpFake) run(_ context.Context, _, _ string, args ...string) (string, error) {
	f.calls = append(f.calls, args)
	if args[0] == "plugin" && args[1] == "list" {
		if f.listErr != nil {
			return "", f.listErr
		}
		if strings.HasPrefix(args[2], "--status=active-network") {
			return "", nil
		}
		return f.active, nil
	}
	key := strings.Join(args[:2], " ")
	if msg, ok := f.fail[key]; ok {
		return "boom", errors.New(msg)
	}
	return "", nil
}

// ran returns the calls that are not the plugin list, as "cmd flags" strings.
func (f *wpFake) ran() []string {
	var out []string
	for _, c := range f.calls {
		if c[0] == "plugin" && c[1] == "list" {
			continue
		}
		out = append(out, strings.Join(c, " "))
	}
	return out
}

func useWPFake(t *testing.T, f *wpFake) {
	t.Helper()
	prev := wpRun
	wpRun = f.run
	t.Cleanup(func() { wpRun = prev })
}

const isoFlags = "--skip-plugins=plugin-a,plugin-b --skip-themes"

func TestCacheIsolationArgs_SkipsEveryOtherActivePlugin(t *testing.T) {
	useWPFake(t, &wpFake{active: "plugin-a\njabali-cache\nplugin-b\n"})
	got := strings.Join(cachePluginIsolationArgs(context.Background(), "bob", "/home/bob/x"), " ")
	if got != isoFlags {
		t.Errorf("args = %q, want %q", got, isoFlags)
	}
}

// The list itself loads no plugin or theme and makes no update check (no
// outbound call to api.wordpress.org, update transient left alone).
func TestCacheIsolationArgs_ListCallLoadsNothingAndSkipsTheUpdateCheck(t *testing.T) {
	f := &wpFake{active: "plugin-a\n"}
	useWPFake(t, f)
	cachePluginIsolationArgs(context.Background(), "bob", "/home/bob/x")
	if len(f.calls) != 2 {
		t.Fatalf("calls = %v, want one plugin list per status", f.calls)
	}
	for i, status := range []string{"--status=active", "--status=active-network"} {
		got := strings.Join(f.calls[i], " ")
		want := "plugin list " + status + " --field=name --skip-update-check --skip-plugins --skip-themes"
		if got != want {
			t.Errorf("call %d = %q, want %q", i, got, want)
		}
	}
}

// A list too long for one argv string falls back to loading every plugin, so
// the toggle itself still runs; one that fits is passed whole.
func TestCacheIsolationArgs_OverlongListLoadsEveryPlugin(t *testing.T) {
	name := strings.Repeat("p", 200)
	var fits, over []string
	for i := 0; len(strings.Join(fits, ",")) < cacheSkipListMax-300; i++ {
		fits = append(fits, fmt.Sprintf("%s%d", name, i))
	}
	over = append(append([]string{}, fits...), "x"+name, "y"+name)
	if n := len(strings.Join(over, ",")); n <= cacheSkipListMax {
		t.Fatalf("test list is %d bytes, want over %d", n, cacheSkipListMax)
	}
	useWPFake(t, &wpFake{active: strings.Join(fits, "\n")})
	got := cachePluginIsolationArgs(context.Background(), "bob", "/home/bob/x")
	if len(got) != 2 || got[0] != "--skip-plugins="+strings.Join(fits, ",") {
		t.Errorf("a %d-byte list: args = %d items, want the whole list", len(strings.Join(fits, ",")), len(got))
	}
	useWPFake(t, &wpFake{active: strings.Join(over, "\n")})
	got = cachePluginIsolationArgs(context.Background(), "bob", "/home/bob/x")
	if strings.Join(got, " ") != "--skip-themes" {
		t.Errorf("a %d-byte list: args start %.40q, want only --skip-themes", len(strings.Join(over, ",")), strings.Join(got, " "))
	}
}

func TestCacheIsolationArgs_DropsInvalidSlugs(t *testing.T) {
	useWPFake(t, &wpFake{active: "good\nbad name\nWarning: x,y\n$(id)\nok.2_a-b\n"})
	got := strings.Join(cachePluginIsolationArgs(context.Background(), "bob", "/home/bob/x"), " ")
	if want := "--skip-plugins=good,ok.2_a-b --skip-themes"; got != want {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestCacheIsolationArgs_OnlyCachePluginActiveHasNoSkipPlugins(t *testing.T) {
	useWPFake(t, &wpFake{active: "jabali-cache\n"})
	got := cachePluginIsolationArgs(context.Background(), "bob", "/home/bob/x")
	if strings.Join(got, " ") != "--skip-themes" {
		t.Errorf("args = %v, want only --skip-themes (a bare --skip-plugins would skip jabali-cache)", got)
	}
}

func TestCacheIsolationArgs_ListFailureGivesSkipThemesOnly(t *testing.T) {
	useWPFake(t, &wpFake{listErr: errors.New("wp failed")})
	got := cachePluginIsolationArgs(context.Background(), "bob", "/home/bob/x")
	if strings.Join(got, " ") != "--skip-themes" {
		t.Errorf("args = %v, want only --skip-themes", got)
	}
}

// cacheSetEnv is a site with a wp-config.php, the exec seam faked and the
// bundle staged, ready for the handler.
func cacheSetEnv(t *testing.T) (site string) {
	t.Helper()
	_, site = stageEnv(t)
	t.Setenv("JABALI_WP_CACHE_SOURCE", "")
	captureExec(t)
	if err := os.WriteFile(filepath.Join(site, "wp-config.php"), []byte("<?php\n/* That's all, stop editing! */\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return site
}

func runCacheSet(t *testing.T, site string, enable bool) error {
	t.Helper()
	raw, _ := json.Marshal(wordpressCacheSetParams{InstallPath: site, OSUser: "bob", Enable: enable, Prefix: "bob:1"})
	_, err := wordpressCacheSetHandler(context.Background(), raw)
	return err
}

func wpConfigHasBlock(t *testing.T, site string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(site, "wp-config.php"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(b), wpConfigBeginMarker)
}

func TestCacheSet_EnableIsolatesEveryCallThatLoadsTheCachePlugin(t *testing.T) {
	site := cacheSetEnv(t)
	f := &wpFake{active: "plugin-a,jabali-cache,plugin-b"}
	f.active = "plugin-a\njabali-cache\nplugin-b"
	useWPFake(t, f)
	if err := runCacheSet(t, site, true); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"plugin activate jabali-cache " + isoFlags,
		"jabali-cache enable " + isoFlags,
		"jabali-cache verify " + isoFlags,
	}
	if got := f.ran(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("wp calls = %v, want %v", got, want)
	}
}

func TestCacheSet_DisableIsolatesBothCalls(t *testing.T) {
	site := cacheSetEnv(t)
	f := &wpFake{active: "plugin-a\njabali-cache\nplugin-b"}
	useWPFake(t, f)
	if err := runCacheSet(t, site, false); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"jabali-cache disable " + isoFlags,
		"plugin deactivate jabali-cache " + isoFlags,
	}
	if got := f.ran(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("wp calls = %v, want %v", got, want)
	}
}

func TestCacheSet_FailedStepRollsBack(t *testing.T) {
	rollback := []string{"jabali-cache disable " + isoFlags, "plugin deactivate jabali-cache " + isoFlags}
	cases := []struct {
		name, failKey string
		before        []string // calls before the rollback
	}{
		{"activate", "plugin activate", []string{"plugin activate jabali-cache " + isoFlags}},
		{"enable", "jabali-cache enable", []string{"plugin activate jabali-cache " + isoFlags, "jabali-cache enable " + isoFlags}},
		{"verify", "jabali-cache verify", []string{"plugin activate jabali-cache " + isoFlags, "jabali-cache enable " + isoFlags, "jabali-cache verify " + isoFlags}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := cacheSetEnv(t)
			f := &wpFake{active: "plugin-a\njabali-cache\nplugin-b", fail: map[string]string{tc.failKey: "exit 255"}}
			useWPFake(t, f)
			err := runCacheSet(t, site, true)
			if err == nil || !strings.HasSuffix(err.Error(), "(rolled back)") {
				t.Fatalf("err = %v, want one ending in (rolled back)", err)
			}
			want := append(append([]string{}, tc.before...), rollback...)
			if got := f.ran(); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("wp calls = %v, want %v", got, want)
			}
			if wpConfigHasBlock(t, site) {
				t.Error("wp-config.php still has the JABALI_CACHE block after the rollback")
			}
		})
	}
}

func TestCacheSet_FailedRollbackStepSaysIncomplete(t *testing.T) {
	site := cacheSetEnv(t)
	f := &wpFake{active: "plugin-a\njabali-cache\nplugin-b",
		fail: map[string]string{"jabali-cache enable": "exit 1", "plugin deactivate": "exit 1"}}
	useWPFake(t, f)
	err := runCacheSet(t, site, true)
	if err == nil || !strings.Contains(err.Error(), "rollback incomplete") || !strings.Contains(err.Error(), "plugin deactivate") {
		t.Fatalf("err = %v, want rollback incomplete naming plugin deactivate", err)
	}
	if strings.Contains(err.Error(), "(rolled back)") {
		t.Errorf("err = %v claims a rollback that did not finish", err)
	}
}
