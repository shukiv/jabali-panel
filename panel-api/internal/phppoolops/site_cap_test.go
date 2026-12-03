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

func u32p(v uint32) *uint32 { return &v }

// GH #2680: precedence is the domain override, then the package value, then the
// default (half the budget, at least 2); the result is clamped to 1..budget.
func TestSiteMaxChildrenPrecedenceAndClamp(t *testing.T) {
	tests := []struct {
		name     string
		budget   uint32
		override *uint32
		pkgMax   uint32
		want     uint32
	}{
		{"default is half the budget", 20, nil, 0, 10},
		{"default floors at 2", 3, nil, 0, 2},
		{"default clamps to a budget of 1", 1, nil, 0, 1},
		{"budget 2 default is 2", 2, nil, 0, 2},
		{"package value replaces the default", 20, nil, 3, 3},
		{"domain override beats the package value", 20, u32p(5), 3, 5},
		{"domain override 1 is allowed", 20, u32p(1), 3, 1},
		{"package value above the budget clamps to it", 20, nil, 30, 20},
		{"domain override above the budget clamps to it", 20, u32p(50), 3, 20},
		{"package 0 keeps the default", 20, nil, 0, 10},
		{"budget 3 with a package value of 3", 3, nil, 3, 3},
		{"budget 1 never gives 0", 1, u32p(0), 0, 1},
		{"budget 0 returns at least 1", 0, nil, 0, 1},
		{"budget 0 with an override returns 1", 0, u32p(7), 0, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, phppoolops.SiteMaxChildren(tc.budget, tc.pkgMax, tc.override))
		})
	}
}

// The package's site cap reaches the apply payload through ReconcileViaAgent.
func TestReconcileViaAgentSendsPackageSiteCap(t *testing.T) {
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.3", PmMode: "ondemand", PmMaxChildren: 20}
	bound := "P1"
	dom := &fakeDomainLister{domains: []models.Domain{{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Name: "a.example.com", PHPPoolID: &bound, IsEnabled: true}}}
	pkgID := "pkg"
	run := func(t *testing.T, pkgRepo repository.PackageRepository) (*fakeAgent, *fakePools) {
		ag := &fakeAgent{}
		pools := &fakePools{list: []models.PHPPool{pool}}
		_ = phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
			Agent:     ag,
			Users:     &fakeUsers{user: &models.User{ID: "U1", Username: username("alice"), PackageID: &pkgID}},
			Overrides: &fakeOverrides{},
			Pools:     pools,
			Packages:  pkgRepo,
			Domains:   dom,
		}, pool)
		return ag, pools
	}

	t.Run("package value 3 is sent as max_children", func(t *testing.T) {
		ag, _ := run(t, &fakePackages{pkg: &models.HostingPackage{ID: pkgID, FpmSiteMaxChildren: 3}})
		sites, ok := ag.params["sites"].([]map[string]any)
		require.True(t, ok)
		require.Len(t, sites, 1)
		assert.Equal(t, uint32(3), sites[0]["max_children"])
	})

	t.Run("orphaned package id uses the default rule", func(t *testing.T) {
		ag, pools := run(t, notFoundPackages{})
		sites := ag.params["sites"].([]map[string]any)
		assert.Equal(t, uint32(10), sites[0]["max_children"])
		assert.Equal(t, "ready", pools.statuses[len(pools.statuses)-1].status)
	})

	t.Run("a package DB error fails the apply and sends nothing", func(t *testing.T) {
		ag, pools := run(t, dbErrPackages{})
		assert.Empty(t, ag.command, "no agent call on a package lookup error")
		require.NotEmpty(t, pools.statuses)
		assert.Equal(t, "error", pools.statuses[len(pools.statuses)-1].status)
	})
}

type notFoundPackages struct{ repository.PackageRepository }

func (notFoundPackages) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return nil, repository.ErrNotFound
}

type dbErrPackages struct{ repository.PackageRepository }

func (dbErrPackages) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return nil, errors.New("db down")
}
