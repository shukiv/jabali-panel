package reconciler

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	sitesTestDomainA = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	sitesTestDomainB = "01BX5ZZKBKACTAV9WEVGEMMVRY"
)

// failingDomainList is a domain repo whose list fails.
type failingDomainList struct{ *fakeDomainRepo }

func (failingDomainList) ListByUserID(context.Context, string, repository.ListOptions) ([]models.Domain, int64, error) {
	return nil, 0, errors.New("db down")
}

func sitesTestUser() *models.User {
	name := "alice"
	return &models.User{ID: "u1", Email: "u1@example.com", Username: &name}
}

func sitesTestPool(id, version string) *models.PHPPool {
	return &models.PHPPool{ID: id, UserID: "u1", PHPVersion: version, PmMode: "ondemand", PmMaxChildren: 20, ProcessIdleTimeoutSeconds: 60}
}

// applyPHPPool sends the pool's bound domains as sites, and keeps a domain whose
// vhost still renders on this pool (vhostPool) after it was rebound away.
func TestApplyPHPPoolSendsSites(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	dr := newFakeDomainRepo()
	pool := sitesTestPool("P1", "8.4")
	bound := "P1"
	other := "P2"
	dr.domains[sitesTestDomainA] = &models.Domain{ID: sitesTestDomainA, Name: "a.example.com", UserID: "u1", PHPPoolID: &bound, IsEnabled: true}
	dr.domains[sitesTestDomainB] = &models.Domain{ID: sitesTestDomainB, Name: "b.example.com", UserID: "u1", PHPPoolID: &other}
	pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	r := New(dr, &fakeUserRepo{users: map[string]*models.User{"u1": sitesTestUser()}}, ag, slog.Default(), Config{}).WithPHPPools(pp)
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }
	r.vhostPool.Store(sitesTestDomainB, "P1")

	r.applyPHPPool(ctx, sitesTestUser(), pool, true)

	call, ok := findAgentCall(ag, "php.pool.apply")
	require.True(t, ok)
	params := call.params.(map[string]any)
	sites, ok := params["sites"].([]map[string]any)
	require.True(t, ok, "sites must be sent")
	require.Len(t, sites, 2)
	// The fake repo lists from a map, so the order is random; the agent doesn't care.
	names := []any{sites[0]["name"], sites[1]["name"]}
	assert.ElementsMatch(t, []any{"a.example.com", "b.example.com"}, names, "a domain still rendered on this pool stays in the pool file")
	assert.Equal(t, uint32(20), params["process_max"])
}

// A failed domain list leaves the pool in error and sends no apply (fail closed).
func TestApplyPHPPoolStopsOnDomainListError(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	pool := sitesTestPool("P1", "8.4")
	pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	dr := failingDomainList{newFakeDomainRepo()}
	r := New(dr, &fakeUserRepo{users: map[string]*models.User{"u1": sitesTestUser()}}, ag, slog.Default(), Config{}).WithPHPPools(pp)
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }

	r.applyPHPPool(ctx, sitesTestUser(), pool, true)

	_, ok := findAgentCall(ag, "php.pool.apply")
	assert.False(t, ok, "no apply when the domain list fails")
	assert.Equal(t, "error", pp.pools["P1"].Status)
}

// A domain's vhost moves to its site socket only once that socket is up.
func TestCreateDomainOnAgentSendsSiteSocketWhenReady(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		ready bool
	}{{"socket up", true}, {"socket not up yet", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ag := &fakeAgent{}
			dr := newFakeDomainRepo()
			pool := sitesTestPool("P1", "8.4")
			bound := "P1"
			dom := &models.Domain{ID: sitesTestDomainA, Name: "a.example.com", UserID: "u1", DocRoot: "/home/alice/public_html", PHPPoolID: &bound, IsEnabled: true}
			dr.domains[dom.ID] = dom
			pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
			r := New(dr, &fakeUserRepo{users: map[string]*models.User{"u1": sitesTestUser()}}, ag, slog.Default(), Config{}).WithPHPPools(pp)
			r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
				return tc.ready && path == "/run/php/jabali-alice/s-01arz3ndektsv4rrffq69g5fav.sock"
			}

			r.createDomainOnAgent(ctx, dom, false)

			call, ok := findAgentCall(ag, "domain.create")
			require.True(t, ok)
			params := call.params.(map[string]any)
			assert.Equal(t, "/run/php/jabali-alice/fpm.sock", params["fpm_socket"], "account socket stays the fallback")
			assert.Equal(t, sitesTestDomainA, params["domain_id"])
			want := ""
			if tc.ready {
				want = "/run/php/jabali-alice/s-01arz3ndektsv4rrffq69g5fav.sock"
			}
			assert.Equal(t, want, params["fpm_site_socket"])
		})
	}
}
