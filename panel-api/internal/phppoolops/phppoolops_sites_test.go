package phppoolops_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type fakeDomainLister struct {
	domains []models.Domain
	err     error
}

func (f *fakeDomainLister) ListByUserID(_ context.Context, _ string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	return f.domains, int64(len(f.domains)), f.err
}

func boundTo(id string) *string { return &id }

// GH #2680: the sites of a pool are the domains bound to it, plus the ones kept
// by the reconciler; web-off domains have no vhost and are left out; a
// suspended domain stays listed. Each site's cap is half the pool's, at least 2.
func TestPoolSitesFiltersBoundDomains(t *testing.T) {
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.4", PmMaxChildren: 20}
	domains := []models.Domain{
		{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Name: "a.example.com", PHPPoolID: boundTo("P1"), IsEnabled: true},
		{ID: "01BX5ZZKBKACTAV9WEVGEMMVRY", Name: "b.example.com", PHPPoolID: boundTo("P2")},
		{ID: "01CN00000000000000000000AA", Name: "c.example.com", PHPPoolID: boundTo("P1"), WebDisabled: true},
		{ID: "01CN00000000000000000000BB", Name: "d.example.com"},
		{ID: "01CN00000000000000000000CC", Name: "e.example.com", PHPPoolID: boundTo("P1"), IsEnabled: false},
	}
	keep := func(id string) bool { return id == "01CN00000000000000000000BB" }

	got := phppoolops.PoolSites(pool, "alice", true, domains, keep, 0)
	var names []string
	for _, s := range got {
		names = append(names, s["name"].(string))
		assert.Equal(t, uint32(10), s["max_children"])
	}
	assert.Equal(t, []string{"a.example.com", "d.example.com", "e.example.com"}, names)

	small := phppoolops.PoolSites(models.PHPPool{ID: "P1", PHPVersion: "8.4", PmMaxChildren: 3}, "alice", true, domains[:1], nil, 0)
	require.Len(t, small, 1)
	assert.Equal(t, uint32(2), small[0]["max_children"], "cap floors at 2")
}

func TestAddPoolSitesSendsSitesAndProcessMax(t *testing.T) {
	params := map[string]any{}
	phppoolops.AddPoolSites(params, models.PHPPool{PmMaxChildren: 20}, []map[string]any{{"id": "x"}})
	assert.Len(t, params["sites"], 1)
	assert.Equal(t, uint32(20), params["process_max"])
}

func TestReconcileViaAgentSendsSites(t *testing.T) {
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.3", PmMode: "ondemand", PmMaxChildren: 20}
	ag := &fakeAgent{}
	dom := &fakeDomainLister{domains: []models.Domain{
		{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Name: "a.example.com", PHPPoolID: boundTo("P1"), IsEnabled: true},
	}}
	err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
		Agent:     ag,
		Users:     &fakeUsers{user: &models.User{ID: "U1", Username: username("alice")}},
		Overrides: &fakeOverrides{},
		Pools:     &fakePools{list: []models.PHPPool{pool}},
		Domains:   dom,
	}, pool)
	require.NoError(t, err)
	sites, ok := ag.params["sites"].([]map[string]any)
	require.True(t, ok, "sites must be sent")
	require.Len(t, sites, 1)
	assert.Equal(t, "a.example.com", sites[0]["name"])
	assert.Equal(t, uint32(20), ag.params["process_max"])
}

// A failed domain list must not reach the agent: the apply would drop the
// sites' sections from the pool file (fail closed).
func TestReconcileViaAgentStopsOnDomainListError(t *testing.T) {
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.3", PmMode: "ondemand", PmMaxChildren: 20}
	ag := &fakeAgent{}
	pools := &fakePools{list: []models.PHPPool{pool}}
	err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
		Agent:     ag,
		Users:     &fakeUsers{user: &models.User{ID: "U1", Username: username("alice")}},
		Overrides: &fakeOverrides{},
		Pools:     pools,
		Domains:   &fakeDomainLister{err: errors.New("db down")},
	}, pool)
	require.Error(t, err)
	assert.Empty(t, ag.command, "no agent call when the domain list fails")
	require.Len(t, pools.statuses, 1)
	assert.Equal(t, "error", pools.statuses[0].status)
}
