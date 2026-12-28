package commands

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type purgeReq struct {
	Domain string   `json:"domain"`
	Paths  []string `json:"paths"`
}

type aliasFixture struct {
	sites    string
	docroot  string
	purged   []string // domains passed to the purge
	warmHost []string
	warmKey  []string
	purgeReq []purgeReq
	scans    int
}

func newAliasFixture(t *testing.T) *aliasFixture {
	t.Helper()
	a := &aliasFixture{sites: t.TempDir(), docroot: t.TempDir()}
	oSites, oPurge, oWarm, oIdx := wpPurgeSitesDir, wpPurgeRunPurge, wpPurgeStartWarm, wpPurgeNameIndex
	t.Cleanup(func() {
		wpPurgeSitesDir, wpPurgeRunPurge, wpPurgeStartWarm, wpPurgeNameIndex = oSites, oPurge, oWarm, oIdx
	})
	wpPurgeSitesDir = a.sites
	wpPurgeRunPurge = func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		_ = json.Unmarshal(raw, &p)
		a.purged = append(a.purged, p.Domain)
		var pr purgeReq
		_ = json.Unmarshal(raw, &pr)
		a.purgeReq = append(a.purgeReq, pr)
		return nil, nil
	}
	wpPurgeStartWarm = func(_ context.Context, k, h string, _ []string, _ bool, _ *slog.Logger) {
		a.warmKey = append(a.warmKey, k)
		a.warmHost = append(a.warmHost, h)
	}
	real := wpPurgeNameIndex
	wpPurgeNameIndex = func() map[string][]string { a.scans++; return real() }
	return a
}

func (a *aliasFixture) vhost(t *testing.T, name, names string) {
	t.Helper()
	body := "server {\n    server_name " + names + ";\n    root " + a.docroot + ";\n    fastcgi_cache jabali_fcgi;\n}\n"
	if err := os.WriteFile(filepath.Join(a.sites, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCoalesceAndPurge_WwwHostPurgesItsVhost(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "example.test.conf", "example.test www.example.test")
	it := spoolItem(t, "www.example.test", os.Getuid(), []string{"/"})
	coalesceAndPurge(context.Background(), []*wpPurgeItem{it}, quietLog())
	if !reflect.DeepEqual(a.purged, []string{"example.test"}) {
		t.Fatalf("purged domains = %v, want [example.test]", a.purged)
	}
	if !reflect.DeepEqual(a.warmHost, []string{"www.example.test"}) {
		t.Fatalf("warm hosts = %v, want [www.example.test]", a.warmHost)
	}
	if exists(it.path) {
		t.Fatal("spool file should be removed")
	}
}

func TestCoalesceAndPurge_WwwHostOwnedByAnotherUIDIsRefused(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "example.test.conf", "example.test www.example.test")
	coalesceAndPurge(context.Background(), []*wpPurgeItem{spoolItem(t, "www.example.test", os.Getuid()+1, nil)}, quietLog())
	if len(a.purged) != 0 || len(a.warmHost) != 0 {
		t.Fatalf("purged=%v warm=%v, want none", a.purged, a.warmHost)
	}
}

func TestCoalesceAndPurge_HostInTwoVhostsIsRefused(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "one.test.conf", "one.test shared.test")
	a.vhost(t, "two.test.conf", "two.test shared.test")
	it := spoolItem(t, "shared.test", os.Getuid(), nil)
	coalesceAndPurge(context.Background(), []*wpPurgeItem{it}, quietLog())
	if len(a.purged) != 0 || len(a.warmHost) != 0 {
		t.Fatalf("purged=%v warm=%v, want none", a.purged, a.warmHost)
	}
	if exists(it.path) {
		t.Fatal("spool file should be removed")
	}
}

func TestCoalesceAndPurge_HostInNoVhostWarnsAndDrops(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "example.test.conf", "example.test")
	it := spoolItem(t, "nobody.test", os.Getuid(), nil)
	var sb strings.Builder
	log := slog.New(slog.NewTextHandler(&sb, nil))
	coalesceAndPurge(context.Background(), []*wpPurgeItem{it}, log)
	if len(a.purged) != 0 || !strings.Contains(sb.String(), "no nginx vhost for host") || exists(it.path) {
		t.Fatalf("purged=%v log=%q exists=%v", a.purged, sb.String(), exists(it.path))
	}
}

func TestCoalesceAndPurge_NameIndexBuiltOncePerCall(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "example.test.conf", "example.test www.example.test shop.example.test")
	coalesceAndPurge(context.Background(), []*wpPurgeItem{
		spoolItem(t, "www.example.test", os.Getuid(), nil),
		spoolItem(t, "shop.example.test", os.Getuid(), nil),
	}, quietLog())
	if a.scans != 1 || len(a.purged) != 1 {
		t.Fatalf("scans=%d purged=%v, want 1 scan and 1 purge (one vhost)", a.scans, a.purged)
	}
}

func TestCoalesceAndPurge_NamesOfOneVhostPurgeAndWarmOnce(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "example.test.conf", "example.test www.example.test")
	www := spoolItem(t, "www.example.test", os.Getuid(), []string{"/a"})
	apex := spoolItem(t, "example.test", os.Getuid(), []string{"/b"})
	coalesceAndPurge(context.Background(), []*wpPurgeItem{www, apex}, quietLog())
	if len(a.purgeReq) != 1 || a.purgeReq[0].Domain != "example.test" {
		t.Fatalf("purges = %+v, want one for example.test", a.purgeReq)
	}
	got := strings.Join(a.purgeReq[0].Paths, ",")
	if !strings.Contains(got, "/a") || !strings.Contains(got, "/b") {
		t.Fatalf("purge paths = %q, want /a and /b", got)
	}
	if !reflect.DeepEqual(a.warmHost, []string{"www.example.test"}) || !reflect.DeepEqual(a.warmKey, []string{"example.test"}) {
		t.Fatalf("warm host=%v key=%v, want [www.example.test] / [example.test]", a.warmHost, a.warmKey)
	}
	if exists(www.path) || exists(apex.path) {
		t.Fatal("both spool files should be removed")
	}
}

func TestCoalesceAndPurge_WholeDomainWinsAcrossNames(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "example.test.conf", "example.test www.example.test alias.example.test")
	coalesceAndPurge(context.Background(), []*wpPurgeItem{
		spoolItem(t, "www.example.test", os.Getuid(), nil),
		spoolItem(t, "alias.example.test", os.Getuid(), []string{"/x"}),
	}, quietLog())
	if len(a.purgeReq) != 1 || len(a.purgeReq[0].Paths) != 0 {
		t.Fatalf("purges = %+v, want one whole-domain purge", a.purgeReq)
	}
}

func TestCoalesceAndPurge_DifferentVhostsPurgeSeparately(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "one.test.conf", "one.test www.one.test")
	a.vhost(t, "two.test.conf", "two.test www.two.test")
	coalesceAndPurge(context.Background(), []*wpPurgeItem{
		spoolItem(t, "www.one.test", os.Getuid(), []string{"/"}),
		spoolItem(t, "www.two.test", os.Getuid(), []string{"/"}),
	}, quietLog())
	if !reflect.DeepEqual(a.purged, []string{"one.test", "two.test"}) {
		t.Fatalf("purged = %v, want [one.test two.test]", a.purged)
	}
}

func TestCoalesceAndPurge_RefusedNameNextToPassingNameOfSameVhost(t *testing.T) {
	a := newAliasFixture(t)
	a.vhost(t, "example.test.conf", "example.test www.example.test")
	bad := spoolItem(t, "www.example.test", os.Getuid()+1, []string{"/evil"})
	good := spoolItem(t, "example.test", os.Getuid(), []string{"/ok"})
	coalesceAndPurge(context.Background(), []*wpPurgeItem{bad, good}, quietLog())
	if len(a.purgeReq) != 1 || !reflect.DeepEqual(a.purgeReq[0].Paths, []string{"/ok"}) {
		t.Fatalf("purges = %+v, want one purge of [/ok]", a.purgeReq)
	}
	if exists(bad.path) || exists(good.path) {
		t.Fatal("both spool files should be removed")
	}
}
