package commands

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type purgeFixture struct {
	cache, vhosts string
}

func newPurgeFixture(t *testing.T) *purgeFixture {
	t.Helper()
	f := &purgeFixture{cache: t.TempDir(), vhosts: t.TempDir()}
	oc, ov := fastcgiCacheRoot, purgeVhostDir
	fastcgiCacheRoot, purgeVhostDir = f.cache, f.vhosts
	t.Cleanup(func() { fastcgiCacheRoot, purgeVhostDir = oc, ov })
	return f
}

func (f *purgeFixture) conf(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.vhosts, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// entry writes a cache file at nginx's md5 location for key and returns its path.
func (f *purgeFixture) entry(t *testing.T, key string) string {
	t.Helper()
	sum := md5.Sum([]byte(key))
	h := hex.EncodeToString(sum[:])
	p := filepath.Join(f.cache, h[31:32], h[29:31], h)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("\x00\x01junk\nKEY: "+key+"\n\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func purge(t *testing.T, params map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(params)
	res, err := nginxCachePurgeHandler(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return res.(map[string]any)
}

func TestNginxCachePurge_WholeDomainCoversOwnVhostNames(t *testing.T) {
	f := newPurgeFixture(t)
	f.conf(t, "example.test.conf", "server {\n    server_name example.test www.example.test;\n}\n")
	bare := f.entry(t, "httpsGETexample.test/")
	www := f.entry(t, "httpsGETwww.example.test/x")
	other := f.entry(t, "httpsGETother.test/")
	sub := f.entry(t, "httpsGETsub.example.test/")
	res := purge(t, map[string]any{"domain": "example.test"})
	if exists(bare) || exists(www) {
		t.Fatal("example.test and www.example.test entries should be purged")
	}
	if !exists(other) || !exists(sub) {
		t.Fatal("other.test and sub.example.test entries must stay")
	}
	if res["purged"] != 2 {
		t.Fatalf("purged = %v, want 2", res["purged"])
	}
	if want := []string{"example.test", "www.example.test"}; !reflect.DeepEqual(res["hosts"], want) {
		t.Fatalf("hosts = %v, want %v", res["hosts"], want)
	}
}

func TestNginxCachePurge_PathFastPathCoversWwwHost(t *testing.T) {
	f := newPurgeFixture(t)
	f.conf(t, "example.test.conf", "server {\n    server_name example.test www.example.test;\n}\n")
	www := f.entry(t, "httpsGETwww.example.test/a")
	keep := f.entry(t, "httpsGETwww.example.test/b")
	res := purge(t, map[string]any{"domain": "example.test", "paths": []string{"/a"}})
	if exists(www) || !exists(keep) || res["purged"] != 1 {
		t.Fatalf("www /a exists=%v, /b exists=%v, purged=%v", exists(www), exists(keep), res["purged"])
	}
}

// Without its own conf only the exact name is purged: another vhost listing the
// domain must never widen it.
func TestNginxCachePurge_NoOwnConfNeverScansOtherConfs(t *testing.T) {
	f := newPurgeFixture(t)
	f.conf(t, "other.conf", "server {\n    server_name other.test example.test www.example.test;\n}\n")
	bare := f.entry(t, "httpsGETexample.test/")
	www := f.entry(t, "httpsGETwww.example.test/")
	res := purge(t, map[string]any{"domain": "example.test"})
	if exists(bare) || !exists(www) || res["purged"] != 1 {
		t.Fatalf("bare exists=%v www exists=%v purged=%v", exists(bare), exists(www), res["purged"])
	}
	if want := []string{"example.test"}; !reflect.DeepEqual(res["hosts"], want) {
		t.Fatalf("hosts = %v, want %v", res["hosts"], want)
	}
}

func TestNginxCachePurge_IgnoresUnusableNamesInOwnConf(t *testing.T) {
	f := newPurgeFixture(t)
	f.conf(t, "example.test.conf", "server {\n    server_name example.test _ *.example.test ~^w.*$ -bad..name;\n}\n")
	res := purge(t, map[string]any{"domain": "example.test"})
	if want := []string{"example.test"}; !reflect.DeepEqual(res["hosts"], want) {
		t.Fatalf("hosts = %v, want %v", res["hosts"], want)
	}
}

func TestNginxCachePurge_FastPathCapsHostsAndLogsIt(t *testing.T) {
	f := newPurgeFixture(t)
	var names []string
	for i := 0; i < 40; i++ {
		names = append(names, "h"+string(rune('a'+i/26))+string(rune('a'+i%26))+".example.test")
	}
	// The domain sorts after every alias: it must still be inside the cap, and
	// the last alias is past it.
	f.conf(t, "zz.test.conf", "server {\n    server_name zz.test "+strings.Join(names, " ")+";\n}\n")
	last := f.entry(t, "httpsGET"+names[len(names)-1]+"/a")
	first := f.entry(t, "httpsGETzz.test/a")
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	res := purge(t, map[string]any{"domain": "zz.test", "paths": []string{"/a"}})
	if hosts, _ := res["hosts"].([]string); len(hosts) == 0 || hosts[0] != "zz.test" {
		t.Fatalf("hosts = %v, want the requested domain first", res["hosts"])
	}
	if exists(first) || !exists(last) || res["purged"] != 1 {
		t.Fatalf("first exists=%v last exists=%v purged=%v", exists(first), exists(last), res["purged"])
	}
	if !strings.Contains(buf.String(), "cap=32") || !strings.Contains(buf.String(), "names=41") {
		t.Fatalf("cap not logged: %q", buf.String())
	}
}
