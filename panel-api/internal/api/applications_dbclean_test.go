package api

import (
	"context"
	"strings"
	"testing"
)

// The flush after a cleanup removes this install's object-cache keys and
// nothing else: another install of the same tenant and the tenant's own
// Redis keys stay.
func TestWPDBCleanFlushObjectCache_OnlyThisInstallsKeys(t *testing.T) {
	mr, rdb := newMiniRedis(t)
	defer mr.Close()
	g := stubGCRedis(t, mr, map[string]string{installACLUser("bob", gcA): gcToken(gcA)})
	pA := gcPrefix(gcA)
	own := []string{pA + "gen:o", pA + "o5:options:1:siteurl", pA + "o5:posts:1:5", pA + "page:x"}
	others := []string{gcPrefix(gcB) + "o1:options:1:siteurl", "jt:bob:session:1", "jt:bob:queue:jobs", "jc:bob:notaninstall"}
	kv := map[string]string{}
	for _, k := range append(append([]string{}, own...), others...) {
		kv[k] = "v"
	}
	setKeys(t, mr, kv)
	if err := mr.DB(0).Set("jt:bob:session:2", "v"); err != nil {
		t.Fatal(err)
	}
	inst := gcInstall(gcA, true, "ready", "")
	cfg := ApplicationHandlerConfig{Redis: rdb, CacheTokenSecret: gcSecret, CacheTokenSalts: gcSalts{}}

	step, ok := wpDBCleanFlushObjectCache(context.Background(), cfg, &inst, "bob", true)
	if !ok || !step.OK || step.Step != "object_cache" || !strings.Contains(step.Detail, "removed 4 keys") {
		t.Fatalf("step: %+v ok=%v", step, ok)
	}
	for _, k := range own {
		if mr.DB(wpCacheDB).Exists(k) {
			t.Errorf("key %q survived the flush", k)
		}
	}
	for _, k := range others {
		if !mr.DB(wpCacheDB).Exists(k) {
			t.Errorf("key %q of the same tenant was removed", k)
		}
	}
	if !mr.DB(0).Exists("jt:bob:session:2") {
		t.Error("a tenant key in another database was removed")
	}
	for _, u := range g.unlink {
		if u.user != installACLUser("bob", gcA) {
			t.Errorf("a delete went through %s, want the install's own account", u.user)
		}
		for _, k := range u.keys {
			if !strings.HasPrefix(k, pA) {
				t.Errorf("deleted %q: outside the install's prefix", k)
			}
		}
	}
}

// An object cache that can't be flushed through the install's own prefix is
// reported; nothing wider is tried.
func TestWPDBCleanFlushObjectCache_SaysWhenItCant(t *testing.T) {
	mr, rdb := newMiniRedis(t)
	defer mr.Close()
	g := stubGCRedis(t, mr, map[string]string{}) // the install's account is not there
	pA := gcPrefix(gcA)
	setKeys(t, mr, map[string]string{pA + "o5:x": "v", "jt:bob:session:1": "v"})
	managed, unmanaged := gcInstall(gcA, true, "ready", ""), gcInstall(gcA, false, "ready", "")
	objectOff := gcInstall(gcA, true, "ready", `{"object_cache_enabled":false}`)
	full := ApplicationHandlerConfig{Redis: rdb, CacheTokenSecret: gcSecret, CacheTokenSalts: gcSalts{}}
	for name, c := range map[string]struct {
		cfg    ApplicationHandlerConfig
		osUser string
		dropIn bool
	}{
		"no Redis client":           {ApplicationHandlerConfig{CacheTokenSecret: gcSecret, CacheTokenSalts: gcSalts{}}, "bob", false},
		"no secret":                 {ApplicationHandlerConfig{Redis: rdb, CacheTokenSalts: gcSalts{}}, "bob", false},
		"no account name":           {full, "", false},
		"the install's account":     {full, "bob", false},
		"another plugin's drop-in":  {full, "bob", true},
		"object half off, drop-in":  {full, "bob", true},
		"cache off, drop-in":        {full, "bob", true},
		"cache off, drop-in, no db": {ApplicationHandlerConfig{}, "bob", true},
	} {
		inst := managed
		switch {
		case strings.HasPrefix(name, "cache off"):
			inst = unmanaged
		case strings.HasPrefix(name, "object half off"):
			inst = objectOff
		}
		step, ok := wpDBCleanFlushObjectCache(context.Background(), c.cfg, &inst, c.osUser, c.dropIn)
		if !ok || step.OK || !strings.HasPrefix(step.Detail, WPDBCleanFlushManually) {
			t.Errorf("%s: step %+v ok=%v, want it failed with %q", name, step, ok, WPDBCleanFlushManually)
		}
	}
	for _, k := range []string{pA + "o5:x", "jt:bob:session:1"} {
		if !mr.DB(wpCacheDB).Exists(k) {
			t.Errorf("key %q was removed by a flush that failed", k)
		}
	}
	if len(g.unlink) != 0 {
		t.Errorf("deletes went through: %+v", g.unlink)
	}
	// No object cache at all: no step.
	if _, ok := wpDBCleanFlushObjectCache(context.Background(), full, &unmanaged, "bob", false); ok {
		t.Error("a site without an object cache got an object-cache step")
	}
}
