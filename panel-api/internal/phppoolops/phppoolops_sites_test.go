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

// GH #2680 phase 2: dedicated domains are served first (AllocateWorkers). An
// accepted dedicated site is sent dedicated:true with its master's cap; the
// sections share the remaining process_max. Rejected dedicated sites go as
// dedicated:false sections.
func TestPoolSitesAllocServesDedicatedFirst(t *testing.T) {
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.4", PmMaxChildren: 20}
	domains := []models.Domain{
		{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Name: "a.example.com", PHPPoolID: boundTo("P1"), IsEnabled: true, PHPDedicated: true},
		{ID: "01BX5ZZKBKACTAV9WEVGEMMVRY", Name: "b.example.com", PHPPoolID: boundTo("P1"), IsEnabled: true, PHPDedicated: true},
		{ID: "01CN00000000000000000000AA", Name: "c.example.com", PHPPoolID: boundTo("P1"), IsEnabled: true},
	}
	sites, processMax := phppoolops.PoolSitesAlloc(pool, "alice", true, domains, nil, 0)
	require.Len(t, sites, 3)
	// A is accepted (cap 10, leaves 10 >= floor 4). B would leave 0: rejected.
	assert.Equal(t, true, sites[0]["dedicated"])
	assert.Equal(t, uint32(10), sites[0]["max_children"])
	assert.Equal(t, false, sites[1]["dedicated"], "B has no master: it is a section")
	assert.Equal(t, uint32(5), sites[1]["max_children"], "sections share the remaining 10")
	assert.Equal(t, false, sites[2]["dedicated"])
	assert.Equal(t, uint32(5), sites[2]["max_children"])
	assert.Equal(t, uint32(10), processMax, "account process.max is the budget left after A")
}

// Sites with no dedicated domain keep today's caps and the whole pool as
// process.max, so an account without dedicated masters is unchanged.
func TestPoolSitesAllocNoDedicatedIsUnchanged(t *testing.T) {
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.4", PmMaxChildren: 20}
	domains := []models.Domain{{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Name: "a.example.com", PHPPoolID: boundTo("P1"), IsEnabled: true}}
	sites, processMax := phppoolops.PoolSitesAlloc(pool, "alice", true, domains, nil, 0)
	require.Len(t, sites, 1)
	assert.Equal(t, uint32(10), sites[0]["max_children"])
	assert.Equal(t, false, sites[0]["dedicated"])
	assert.Equal(t, uint32(20), processMax)
}

func TestAddPoolSitesAllocSetsGivenProcessMax(t *testing.T) {
	params := map[string]any{}
	phppoolops.AddPoolSitesAlloc(params, 10, []map[string]any{{"id": "x"}})
	assert.Equal(t, uint32(10), params["process_max"])
}

// Finding F: a dedicated domain rebound to pool P2 whose vhost still renders on
// P1 is a kept section on P1. It takes no dedicated budget there.
func TestPoolSitesKeptDedicatedDomainIsASectionOnItsOldPool(t *testing.T) {
	old := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.4", PmMaxChildren: 20}
	d := models.Domain{ID: dedDomainA, Name: "a.example.com", PHPPoolID: boundTo("P2"), IsEnabled: true, PHPDedicated: true}
	keep := func(id string) bool { return id == dedDomainA }
	sites, processMax := phppoolops.PoolSitesAlloc(old, "alice", true, []models.Domain{d}, keep, 10)
	require.Len(t, sites, 1)
	assert.Equal(t, false, sites[0]["dedicated"], "kept on P1, so a section there")
	assert.Equal(t, uint32(20), processMax, "no dedicated budget is taken on the old pool")
}
