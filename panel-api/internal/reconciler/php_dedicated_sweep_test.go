package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const dedSlugA = "alice-s01arz3ndektsv4rrffq69g5fav"

// dedListPayload is php.pool.dedicated.list's answer for the given masters.
func dedListPayload(t *testing.T, masters ...[2]string) json.RawMessage {
	t.Helper()
	type entry struct {
		Slug     string `json:"slug"`
		Username string `json:"username"`
	}
	out := []entry{}
	for _, m := range masters {
		out = append(out, entry{Slug: m[0], Username: m[1]})
	}
	raw, err := json.Marshal(map[string]any{"masters": out})
	require.NoError(t, err)
	return raw
}

func callsOf(ag *fakeAgent, method string) []fakeCall {
	ag.mu.Lock()
	defer ag.mu.Unlock()
	var out []fakeCall
	for _, c := range ag.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

// reapFixture: alice owns pool P1 (8.4, default) and the given domains.
func reapFixture(t *testing.T, ag *fakeAgent, doms ...*models.Domain) *Reconciler {
	t.Helper()
	r, _, _ := dedReconciler(t, ag, doms...)
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }
	return r
}

// dedIniOverrides has no pool overrides; the sweep needs the repo wired.
type dedIniOverrides struct {
	repository.PHPPoolIniOverrideRepository
}

func (dedIniOverrides) ListByPool(context.Context, string) ([]models.PHPPoolIniOverride, error) {
	return nil, nil
}

// Owners the reaper may remove are known users; a slug is kept while a live
// domain's vhost still uses it, and removed only after the drain.
func TestReapDedicatedFPMRemovesUnwantedAfterDrain(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "alice"}),
	}}
	dom := dedDomain(dedDomA, "a.example.com")
	dom.PHPDedicated = false // flag off: the master is no longer wanted
	r := reapFixture(t, ag, dom)
	r.vhostSocket.Store(dedDomA, "/run/php/jabali-alice/fpm.sock") // vhost already moved back

	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 1)
	assert.Empty(t, callsOf(ag, "php.pool.remove"), "first sighting only starts the drain timer")

	r.dedicatedMu.Lock()
	r.dedicatedReleasable[dedSlugA] = time.Now().Add(-2 * dedicatedDrain)
	r.dedicatedMu.Unlock()
	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 1)

	rm := callsOf(ag, "php.pool.remove")
	require.Len(t, rm, 1)
	assert.Equal(t, map[string]any{"username": "alice", "slug": dedSlugA}, rm[0].params)
}

// A master a live vhost still uses is kept, however old its timer is.
func TestReapDedicatedFPMKeepsMasterInUse(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "alice"}),
	}}
	dom := dedDomain(dedDomA, "a.example.com")
	dom.PHPDedicated = false
	r := reapFixture(t, ag, dom)
	r.vhostSocket.Store(dedDomA, "/run/php/jabali-"+dedSlugA+"/fpm.sock")
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 1)
	assert.Empty(t, callsOf(ag, "php.pool.remove"))
}

// After a panel restart vhostSocket is empty for a live domain: keep (unknown).
func TestReapDedicatedFPMKeepsWhenVhostUnknown(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "alice"}),
	}}
	dom := dedDomain(dedDomA, "a.example.com")
	dom.PHPDedicated = false
	r := reapFixture(t, ag, dom)
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 1)
	assert.Empty(t, callsOf(ag, "php.pool.remove"))
}

// Fail safe: a failed list removes nothing.
func TestReapDedicatedFPMListErrorRemovesNothing(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{errByMethod: map[string]error{"php.pool.dedicated.list": errors.New("boom")}}
	dom := dedDomain(dedDomA, "a.example.com")
	dom.PHPDedicated = false
	r := reapFixture(t, ag, dom)
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 1)
	assert.Empty(t, callsOf(ag, "php.pool.remove"))
}

// Fail safe: a master whose owner is not a known user is never removed.
func TestReapDedicatedFPMNeverRemovesUnknownOwner(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "ghost"}),
	}}
	r := reapFixture(t, ag)
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, nil, 0)
	assert.Empty(t, callsOf(ag, "php.pool.remove"))
}

// Fail safe: a domain list cut at the page limit makes the reaper stand down.
func TestReapDedicatedFPMStandsDownOnTruncatedDomainList(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "alice"}),
	}}
	dom := dedDomain(dedDomA, "a.example.com")
	dom.PHPDedicated = false
	r := reapFixture(t, ag, dom)
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 2)
	assert.Empty(t, callsOf(ag, "php.pool.remove"))
}

// A domain deleted from the panel (not in the list) has no vhost to keep: its
// master is drained and removed.
func TestReapDedicatedFPMRemovesDeletedDomainsMaster(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "alice"}),
	}}
	r := reapFixture(t, ag)
	r.vhostSocket.Store(dedDomA, "/run/php/jabali-"+dedSlugA+"/fpm.sock")
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, nil, 0)
	assert.Len(t, callsOf(ag, "php.pool.remove"), 1)
}

// A web-off domain's vhost renders nothing: its master is not kept for it.
func TestReapDedicatedFPMRemovesWebOffDomainsMaster(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "alice"}),
	}}
	dom := dedDomain(dedDomA, "a.example.com")
	dom.PHPDedicated = true
	dom.WebDisabled = true
	r := reapFixture(t, ag, dom)
	r.vhostSocket.Store(dedDomA, "/run/php/jabali-"+dedSlugA+"/fpm.sock")
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 1)
	assert.Len(t, callsOf(ag, "php.pool.remove"), 1)
}

// A wanted (accepted, flagged, web-on) master is never removed.
func TestReapDedicatedFPMKeepsWantedMaster(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugA, "alice"}),
	}}
	dom := dedDomain(dedDomA, "a.example.com")
	r := reapFixture(t, ag, dom)
	r.vhostSocket.Store(dedDomA, "/run/php/jabali-alice/fpm.sock")
	r.dedicatedReleasable = map[string]time.Time{dedSlugA: time.Now().Add(-time.Hour)}

	r.reapDedicatedFPM(ctx, []models.Domain{*dom}, 1)
	assert.Empty(t, callsOf(ag, "php.pool.remove"))
}

// reconcileDedicatedFPM starts an accepted master whose socket is missing, once
// per backoff, and leaves a pool that is not live alone.
func TestReconcileDedicatedFPMStartsMissingMasterWithBackoff(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	dom := dedDomain(dedDomA, "a.example.com")
	r := reapFixture(t, ag, dom)
	r.WithPHPPoolIniOverrides(dedIniOverrides{})
	pool := sitesTestPool("P1", "8.4")
	pool.Status = "active"
	r.phpPools = &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
		return path == "/run/php/jabali-alice/fpm.sock"
	}

	r.reconcileDedicatedFPM(ctx)
	require.Len(t, callsOf(ag, "php.pool.cpu"), 1, "the cap comes first")
	apply := callsOf(ag, "php.pool.apply")
	require.Len(t, apply, 1)
	assert.Equal(t, dedSlugA, apply[0].params.(map[string]any)["slug"])

	r.reconcileDedicatedFPM(ctx)
	assert.Len(t, callsOf(ag, "php.pool.apply"), 1, "backoff: no second start within five minutes")
}

func TestReconcileDedicatedFPMSkipsNotLivePool(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	dom := dedDomain(dedDomA, "a.example.com")
	r := reapFixture(t, ag, dom)
	pool := sitesTestPool("P1", "8.4") // status "" is not live
	r.phpPools = &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return false }

	r.reconcileDedicatedFPM(ctx)
	assert.Empty(t, callsOf(ag, "php.pool.apply"))
	assert.Empty(t, callsOf(ag, "php.pool.cpu"))
}

// Fail closed: no quota known, no master.
func TestReconcileDedicatedFPMNoQuotaNoMaster(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	dom := dedDomain(dedDomA, "a.example.com")
	r := reapFixture(t, ag, dom)
	r.limitOverrides = dedOverridesErr{}
	r.WithPHPPoolIniOverrides(dedIniOverrides{})
	pool := sitesTestPool("P1", "8.4")
	pool.Status = "active"
	r.phpPools = &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return false }

	r.reconcileDedicatedFPM(ctx)
	assert.Empty(t, callsOf(ag, "php.pool.apply"))
	assert.Empty(t, callsOf(ag, "php.pool.cpu"))
}

type dedOverridesErr struct {
	repository.UserLimitOverrideRepository
}

func (dedOverridesErr) FindByUserID(context.Context, string) (*models.UserLimitOverride, error) {
	return nil, errors.New("db down")
}

// The CPU sync: a package edit reaches the master's cap with one php.pool.cpu
// call and no pool reload.
type cpuPkgs struct {
	repository.PackageRepository
	cpu  uint32
	cerr error
}

func (p cpuPkgs) FindByID(context.Context, string) (*models.HostingPackage, error) {
	if p.cerr != nil {
		return nil, p.cerr
	}
	return &models.HostingPackage{ID: "pkg", CPUQuotaPercent: p.cpu}, nil
}

type cpuOverrides struct {
	repository.UserLimitOverrideRepository
}

func (cpuOverrides) ListAll(context.Context) ([]models.UserLimitOverride, error) { return nil, nil }
func (cpuOverrides) FindByUserID(context.Context, string) (*models.UserLimitOverride, error) {
	return nil, repository.ErrNotFound
}

func cpuSyncFixture(t *testing.T, pkgs cpuPkgs) (*Reconciler, *fakeAgent) {
	t.Helper()
	ag := &fakeAgent{}
	dom := dedDomain(dedDomA, "a.example.com")
	pkgID := "pkg"
	alice := sitesTestUser()
	alice.PackageID = &pkgID
	dr := newFakeDomainRepo()
	dr.domains[dom.ID] = dom
	pool := sitesTestPool("P1", "8.4")
	pool.Status = "active"
	pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	r := New(dr, &fakeUserRepo{users: map[string]*models.User{"u1": alice}}, ag, slog.Default(), Config{}).
		WithPHPPools(pp).WithPackages(pkgs).WithLimitOverrides(cpuOverrides{})
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }
	return r, ag
}

func TestReconcileUserLimitsSyncsDedicatedCPU(t *testing.T) {
	r, ag := cpuSyncFixture(t, cpuPkgs{cpu: 80})
	r.ReconcileUserLimits(context.Background())

	cpu := callsOf(ag, "php.pool.cpu")
	require.Len(t, cpu, 1)
	masters := cpu[0].params.(map[string]any)["masters"].([]map[string]any)
	require.Len(t, masters, 1)
	assert.Equal(t, dedSlugA, masters[0]["slug"])
	assert.Equal(t, uint32(40), masters[0]["cpu_quota_percent"])
	assert.Empty(t, callsOf(ag, "php.pool.apply"), "a cap change never reloads the pool")
}

func TestReconcileUserLimitsSkipsCPUSyncOnPackageLookupError(t *testing.T) {
	r, ag := cpuSyncFixture(t, cpuPkgs{cerr: fmt.Errorf("db down")})
	r.ReconcileUserLimits(context.Background())
	assert.Empty(t, callsOf(ag, "php.pool.cpu"), "an unknown quota is never read as none")
}

func TestReconcileUserLimitsSkipsCPUSyncOnOverrideListError(t *testing.T) {
	r, ag := cpuSyncFixture(t, cpuPkgs{cpu: 80})
	r.limitOverrides = overridesListErr{}
	r.ReconcileUserLimits(context.Background())
	assert.Empty(t, callsOf(ag, "php.pool.cpu"))
}

type overridesListErr struct {
	repository.UserLimitOverrideRepository
}

func (overridesListErr) ListAll(context.Context) ([]models.UserLimitOverride, error) {
	return nil, errors.New("db down")
}
func (overridesListErr) FindByUserID(context.Context, string) (*models.UserLimitOverride, error) {
	return nil, repository.ErrNotFound
}

// Fix (GH #2680): a flagged domain the split rejects (no room under the account
// floor) whose vhost still uses its dedicated socket is re-rendered back to its
// section, once per backoff. The reaper then drains and removes its master.
func TestRevertRejectedDedicatedMovesVhostBackAndReapsMaster(t *testing.T) {
	ctx := context.Background()
	const dedSlugB = "alice-s01bx5zzkbkactav9wevgemmvry"
	const dedSockB = "/run/php/jabali-alice-s01bx5zzkbkactav9wevgemmvry/fpm.sock"
	const dedSectB = "/run/php/jabali-alice/s-01bx5zzkbkactav9wevgemmvry.sock"
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"php.pool.dedicated.list": dedListPayload(t, [2]string{dedSlugB, "alice"}),
	}}
	a := dedDomain(dedDomA, "a.example.com")
	b := dedDomain(dedDomB, "b.example.com")
	r, _, _ := dedReconciler(t, ag, a, b)
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool { return true }
	r.WithPHPPoolIniOverrides(dedIniOverrides{})
	pool := sitesTestPool("P1", "8.4")
	pool.Status = "active"
	r.phpPools = &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	r.vhostSocket.Store(dedDomB, dedSockB) // B's vhost still points at its master

	r.revertRejectedDedicated(ctx)
	r.dirtyMu.Lock()
	_, queued := r.dirty[ResourceKey{Kind: KindDomain, ID: dedDomB}]
	r.dirtyMu.Unlock()
	require.True(t, queued, "the rejected domain is re-rendered")

	require.True(t, r.drainOne(ctx))
	creates := callsOf(ag, "domain.create")
	require.NotEmpty(t, creates)
	last := creates[len(creates)-1].params.(map[string]any)
	assert.Equal(t, "b.example.com", last["domain"])
	assert.Equal(t, dedSectB, last["fpm_site_socket"], "the vhost moves back to the section socket")
	got, _ := r.vhostSocket.Load(dedDomB)
	assert.Equal(t, dedSectB, got)

	// Backoff: a vhost that still points at the master is not re-queued again at once.
	r.vhostSocket.Store(dedDomB, dedSockB)
	r.revertRejectedDedicated(ctx)
	r.dirtyMu.Lock()
	_, again := r.dirty[ResourceKey{Kind: KindDomain, ID: dedDomB}]
	r.dirtyMu.Unlock()
	assert.False(t, again, "backoff: no second re-render within five minutes")
	r.vhostSocket.Store(dedDomB, dedSectB)

	// The master is now unwanted and unused: it drains, then is removed.
	r.reapDedicatedFPM(ctx, []models.Domain{*a, *b}, 2)
	assert.Empty(t, callsOf(ag, "php.pool.remove"), "first sighting only starts the drain timer")
	r.dedicatedMu.Lock()
	r.dedicatedReleasable[dedSlugB] = time.Now().Add(-2 * dedicatedDrain)
	r.dedicatedMu.Unlock()
	r.reapDedicatedFPM(ctx, []models.Domain{*a, *b}, 2)
	rm := callsOf(ag, "php.pool.remove")
	require.Len(t, rm, 1)
	assert.Equal(t, map[string]any{"username": "alice", "slug": dedSlugB}, rm[0].params)
}

// dedListActive is php.pool.dedicated.list's answer with the running flag.
func dedListActive(t *testing.T, slug, user string, active bool) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"masters": []map[string]any{{"slug": slug, "username": user, "active": active}}})
	require.NoError(t, err)
	return raw
}

// Finding C: a socket file left by a master systemd gave up on does not count
// as up. The sweep re-applies a listed, inactive master (the apply restarts it).
func TestReconcileDedicatedFPMReappliesInactiveMaster(t *testing.T) {
	for _, tc := range []struct {
		name    string
		active  bool
		listErr error
		applied int
	}{
		{"listed inactive: re-applied", false, nil, 1},
		{"listed active: left alone", true, nil, 0},
		{"list fails: nothing this tick", false, errors.New("agent down"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
				"php.pool.dedicated.list": dedListActive(t, dedSlugA, "alice", tc.active),
			}}
			if tc.listErr != nil {
				ag.errByMethod = map[string]error{"php.pool.dedicated.list": tc.listErr}
			}
			dom := dedDomain(dedDomA, "a.example.com")
			r := reapFixture(t, ag, dom)
			r.WithPHPPoolIniOverrides(dedIniOverrides{})
			pool := sitesTestPool("P1", "8.4")
			pool.Status = "active"
			r.phpPools = &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
			r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
				return path == dedSockA || path == "/run/php/jabali-alice/fpm.sock"
			}

			r.reconcileDedicatedFPM(ctx)
			assert.Len(t, callsOf(ag, "php.pool.apply"), tc.applied)
		})
	}
}
