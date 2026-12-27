package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnscompile"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2846: a subdomain's DNS records published in its parent's zone.

// zoneAgent fails zone calls per zone name, on top of the shared fake agent.
type zoneAgent struct {
	*fakeAgent
	failUpsert map[string]bool
	failDelete map[string]bool
}

func (a *zoneAgent) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if m, ok := params.(map[string]any); ok && method == "dns.zone.upsert" {
		if z, _ := m["zone"].(string); a.failUpsert[z] {
			a.fakeAgent.mu.Lock()
			a.fakeAgent.calls = append(a.fakeAgent.calls, fakeCall{method + ".failed", params})
			a.fakeAgent.mu.Unlock()
			return nil, errors.New("pdns refused the zone")
		}
	}
	if m, ok := params.(map[string]string); ok && method == "dns.zone.delete" {
		if a.failDelete[m["zone"]] {
			a.fakeAgent.mu.Lock()
			a.fakeAgent.calls = append(a.fakeAgent.calls, fakeCall{method + ".failed", params})
			a.fakeAgent.mu.Unlock()
			return nil, errors.New("pdns delete failed")
		}
	}
	return a.fakeAgent.Call(ctx, method, params)
}

type parentWorld struct {
	t     *testing.T
	r     *Reconciler
	agent *zoneAgent
	doms  *fakeDomainRepo
	zones *fakeDNSZoneRepo
	recs  *fakeDNSRecordRepo
	srv   *fakeServerSettingsRepo
}

func newParentWorld(t *testing.T) *parentWorld {
	w := &parentWorld{
		t:     t,
		agent: &zoneAgent{fakeAgent: &fakeAgent{}, failUpsert: map[string]bool{}, failDelete: map[string]bool{}},
		doms:  &fakeDomainRepo{domains: map[string]*models.Domain{}},
		zones: &fakeDNSZoneRepo{zones: map[string]*models.DNSZone{}},
		recs:  &fakeDNSRecordRepo{records: map[string]*models.DNSRecord{}},
		srv: &fakeServerSettingsRepo{settings: &models.ServerSettings{
			PublicIPv4: "192.0.2.1", NS1Name: "ns1.example.net", NS2Name: "ns2.example.net",
			AdminEmail: "admin@example.net", DNSEnabled: true,
		}},
	}
	users := &fakeUserRepo{users: map[string]*models.User{}}
	w.r = New(w.doms, users, w.agent, slog.New(slog.NewTextHandler(os.Stderr, nil)), Config{Interval: time.Second}).
		WithDNSRepos(w.zones, w.recs, w.srv)
	return w
}

// add makes a verified domain with a zone and one apex A record. Mail DNS is
// off (mail provider none), so the only records are the ones a test adds.
func (w *parentWorld) add(name, user string, inParent *bool) *models.Domain {
	d := &models.Domain{
		OwnershipState: verifiedOwnership,
		ID:             "dom-" + name, UserID: user, Name: name, IsEnabled: true,
		MailProvider: models.MailProviderNone, DNSInParentZone: inParent,
	}
	w.doms.domains[d.ID] = d
	z := &models.DNSZone{ID: "zone-" + name, DomainID: d.ID, Name: name, IsEnabled: true,
		RefreshSeconds: 3600, RetrySeconds: 600, ExpireSeconds: 604800, MinimumTTL: 3600}
	w.zones.zones[z.ID] = z
	w.rec(name, "@", "A", "192.0.2.10")
	return d
}

func (w *parentWorld) rec(zoneName, name, typ, content string) *models.DNSRecord {
	r := &models.DNSRecord{ID: "r-" + zoneName + "-" + name + "-" + typ + "-" + content, ZoneID: "zone-" + zoneName,
		Name: name, Type: typ, Content: content, TTL: 300, IsEnabled: true}
	w.recs.records[r.ID] = r
	return r
}

func (w *parentWorld) pass(name string) {
	w.t.Helper()
	w.r.reconcileDNSZone(context.Background(), w.doms.domains["dom-"+name])
}

func (w *parentWorld) col(name string) *string { return w.zones.zones["zone-"+name].PublishedInZoneID }

// log returns "upsert <zone>" / "delete <zone>" entries in call order;
// failed calls carry a "!" prefix.
func (w *parentWorld) log() []string {
	w.agent.fakeAgent.mu.Lock()
	defer w.agent.fakeAgent.mu.Unlock()
	var out []string
	for _, c := range w.agent.fakeAgent.calls {
		switch p := c.params.(type) {
		case map[string]any:
			if z, ok := p["zone"].(string); ok && strings.HasPrefix(c.method, "dns.zone.upsert") {
				out = append(out, strings.TrimPrefix(strings.TrimPrefix(c.method, "dns.zone."), "")+" "+z)
			}
		case map[string]string:
			if strings.HasPrefix(c.method, "dns.zone.delete") {
				out = append(out, strings.TrimPrefix(c.method, "dns.zone.")+" "+p["zone"])
			}
		}
	}
	return out
}

// lastUpsert returns the records of the latest successful push of a zone.
func (w *parentWorld) lastUpsert(zone string) []dnscompile.Record {
	w.agent.fakeAgent.mu.Lock()
	defer w.agent.fakeAgent.mu.Unlock()
	var out []dnscompile.Record
	for _, c := range w.agent.fakeAgent.calls {
		if p, ok := c.params.(map[string]any); ok && c.method == "dns.zone.upsert" && p["zone"] == zone {
			out, _ = p["records"].([]dnscompile.Record)
		}
	}
	return out
}

func pzHas(recs []dnscompile.Record, name, typ string) bool {
	for _, r := range recs {
		if r.Name == name && r.Type == typ {
			return true
		}
	}
	return false
}

func pzIdx(log []string, entry string) int {
	for i, l := range log {
		if l == entry {
			return i
		}
	}
	return -1
}

func pzYes() *bool { b := true; return &b }
func pzNo() *bool  { b := false; return &b }

// (a) The parent is pushed WITH the child before the child's own zone goes.
func TestParentZone_MergePushesParentBeforeDeletingChild(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())

	w.pass("blog.example.com") // not taken over yet: pushes its own zone as today
	require.Contains(t, w.log(), "upsert blog.example.com")
	require.Nil(t, w.col("blog.example.com"))

	w.pass("example.com")
	log := w.log()
	pu, del := pzIdx(log, "upsert example.com"), pzIdx(log, "delete blog.example.com")
	require.GreaterOrEqual(t, pu, 0, "log=%v", log)
	require.Greater(t, del, pu, "the child's zone is removed only after the parent push: %v", log)
	require.True(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "A"), "child record rides in the parent push")
	require.False(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "SOA"))
	require.NotNil(t, w.col("blog.example.com"))
	require.Equal(t, "zone-example.com", *w.col("blog.example.com"))
}

// (b) A failed parent push moves nothing.
func TestParentZone_ParentPushFailureMovesNothing(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.agent.failUpsert["example.com"] = true

	w.pass("example.com")
	require.Equal(t, -1, pzIdx(w.log(), "delete blog.example.com"), "log=%v", w.log())
	require.Nil(t, w.col("blog.example.com"))
}

// (c) A failed delete leaves the column unset and is retried on the next tick.
func TestParentZone_FailedDeleteIsRetried(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.agent.failDelete["blog.example.com"] = true

	w.pass("example.com")
	require.Nil(t, w.col("blog.example.com"))

	delete(w.agent.failDelete, "blog.example.com")
	w.pass("example.com") // the parent push is unchanged and skipped; the takeover still retries
	require.NotNil(t, w.col("blog.example.com"))
	require.Equal(t, "zone-example.com", *w.col("blog.example.com"))
}

// A failed column write is retried too.
func TestParentZone_FailedColumnWriteIsRetried(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.zones.publishedInErr = errors.New("db down")
	w.pass("example.com")
	require.Nil(t, w.col("blog.example.com"))
	w.zones.publishedInErr = nil
	w.pass("example.com")
	require.NotNil(t, w.col("blog.example.com"))
}

// (d) Un-merge: the child's own zone is pushed, forced, before the parent drops it.
func TestParentZone_UnmergePushesChildFirstEvenWithUnchangedLedger(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	child := w.add("blog.example.com", "u1", pzYes())

	w.pass("blog.example.com") // stamps the child's ledger hash
	w.pass("example.com")      // takes the child over
	require.NotNil(t, w.col("blog.example.com"))

	mark := len(w.log())
	child.DNSInParentZone = pzNo()
	w.pass("blog.example.com")
	w.pass("example.com")
	log := w.log()[mark:]
	cu, pu := pzIdx(log, "upsert blog.example.com"), pzIdx(log, "upsert example.com")
	require.GreaterOrEqual(t, cu, 0, "the child's own zone is pushed again even though its content is unchanged: %v", log)
	require.Greater(t, pu, cu, "parent push after the child's own push: %v", log)
	require.Nil(t, w.col("blog.example.com"))
	require.False(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "A"), "the parent dropped the child")
}

// While the child's own push has not happened, the parent keeps the child.
func TestParentZone_ParentKeepsChildUntilOwnZoneIsBack(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	child := w.add("blog.example.com", "u1", pzYes())
	w.pass("example.com")
	require.NotNil(t, w.col("blog.example.com"))

	child.DNSInParentZone = pzNo()
	w.rec("example.com", "www", "A", "192.0.2.77") // forces a new parent push
	w.pass("example.com")                          // child pass has not run: the column still holds the child in the parent
	require.True(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "A"))

	w.agent.failUpsert["blog.example.com"] = true
	w.pass("blog.example.com") // own push fails: column stays
	require.NotNil(t, w.col("blog.example.com"))
	w.pass("example.com")
	require.True(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "A"), "still kept after a failed own push")
}

// (e) A child recorded in the parent never pushes its own zone while merged.
func TestParentZone_MergedChildNeverPushesOwnZone(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.pass("example.com")
	require.NotNil(t, w.col("blog.example.com"))

	mark := len(w.log())
	w.pass("blog.example.com")
	w.pass("blog.example.com")
	require.Empty(t, w.log()[mark:])
}

// (f) A change in the child's records changes the parent's hash.
func TestParentZone_ChildRecordChangePushesParent(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.pass("example.com")

	mark := len(w.log())
	w.pass("example.com") // nothing changed: no push
	require.Equal(t, -1, pzIdx(w.log()[mark:], "upsert example.com"))

	w.rec("blog.example.com", "shop", "A", "192.0.2.55")
	w.pass("example.com")
	require.GreaterOrEqual(t, pzIdx(w.log()[mark:], "upsert example.com"), 0)
	require.True(t, pzHas(w.lastUpsert("example.com"), "shop.blog.example.com", "A"))
}

// (g) Another account's parent never takes the child.
func TestParentZone_OtherAccountParentTakesNothing(t *testing.T) {
	w := newParentWorld(t)
	p := w.add("example.com", "u2", pzNo())
	p.AllowSubdomainDelegation = true
	w.add("blog.example.com", "u1", pzYes())

	w.pass("example.com")
	w.pass("blog.example.com")
	log := w.log()
	require.Equal(t, -1, pzIdx(log, "delete blog.example.com"), "log=%v", log)
	require.GreaterOrEqual(t, pzIdx(log, "upsert blog.example.com"), 0, "the child is pushed as today: %v", log)
	require.False(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "A"))
	require.Nil(t, w.col("blog.example.com"))
}

// A gated (pending) child drops out of the parent's push.
func TestParentZone_PendingChildDropsOutOfParent(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	child := w.add("blog.example.com", "u1", pzYes())
	w.pass("example.com")
	require.True(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "A"))

	child.OwnershipState = pendingOwnership()
	w.pass("example.com")
	require.False(t, pzHas(w.lastUpsert("example.com"), "blog.example.com", "A"))
}

// A read error while deciding pushes nothing and moves nothing.
func TestParentZone_DecisionErrorLeavesZoneAlone(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.r.domains = &failingFindDomains{fakeDomainRepo: w.doms}
	w.pass("blog.example.com")
	require.Empty(t, w.log())
}

type failingFindDomains struct{ *fakeDomainRepo }

func (f *failingFindDomains) FindByName(context.Context, string) (*models.Domain, error) {
	return nil, errors.New("db down")
}

// GH #2846 review R2-1: the ACME hook is another process. If its late push
// re-creates a merged child's own PowerDNS zone, the audit pass of the
// child removes it again, because the more specific zone would hide every
// later record change made through the parent.
func TestParentZone_MergedChildOwnZoneRemovedOnAudit(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.pass("example.com")
	require.NotNil(t, w.col("blog.example.com"))

	// The hook's late push: the child's own zone is live again, column still set.
	_, err := w.agent.Call(context.Background(), "dns.zone.upsert", map[string]any{
		"zone": "blog.example.com", "records": []dnscompile.Record{},
	})
	require.NoError(t, err)

	// A normal pass inside the audit interval sends nothing.
	mark := len(w.log())
	w.pass("blog.example.com")
	require.Empty(t, w.log()[mark:])

	// An audit pass deletes the stale zone and never pushes it.
	actx, _ := withRun(context.Background(), RunAudit)
	w.r.reconcileDNSZone(actx, w.doms.domains["dom-blog.example.com"])
	after := w.log()[mark:]
	require.GreaterOrEqual(t, pzIdx(after, "delete blog.example.com"), 0, "stale own zone deleted: %v", after)
	require.Equal(t, -1, pzIdx(after, "upsert blog.example.com"))
	require.NotNil(t, w.col("blog.example.com"))
}

// A failed audit delete is not stamped, so the next pass retries it.
func TestParentZone_MergedChildAuditDeleteRetried(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.pass("example.com")

	w.agent.failDelete["blog.example.com"] = true
	actx, _ := withRun(context.Background(), RunAudit)
	w.r.reconcileDNSZone(actx, w.doms.domains["dom-blog.example.com"])
	w.agent.failDelete["blog.example.com"] = false
	mark := len(w.log())
	w.pass("blog.example.com")
	require.GreaterOrEqual(t, pzIdx(w.log()[mark:], "delete blog.example.com"), 0)
}

// GH #2846 review R2-2: a merged child's pass has nothing to push, so it
// asks for the parent's pass, where the edit goes live.
func TestParentZone_MergedChildSchedulesParent(t *testing.T) {
	w := newParentWorld(t)
	w.add("example.com", "u1", pzNo())
	w.add("blog.example.com", "u1", pzYes())
	w.pass("example.com")

	w.r.dirtyMu.Lock()
	w.r.dirty = map[ResourceKey]struct{}{}
	w.r.dirtyMu.Unlock()
	w.pass("blog.example.com")
	w.r.dirtyMu.Lock()
	_, queued := w.r.dirty[ResourceKey{Kind: KindDomain, ID: "dom-example.com"}]
	w.r.dirtyMu.Unlock()
	require.True(t, queued, "parent domain scheduled")
}
