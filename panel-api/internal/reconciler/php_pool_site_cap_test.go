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

// dbErrPackageRepo fails every package lookup with a DB error (not NotFound).
type dbErrPackageRepo struct{ *fakePackageRepoMin }

func (dbErrPackageRepo) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return nil, errors.New("db down")
}

// GH #2680: the sweep's apply carries the package's per-site cap, a domain's
// own override wins over it, and a package DB error fails the apply.
func TestApplyPHPPoolSendsPackageSiteCap(t *testing.T) {
	ctx := context.Background()
	pkgID := "pkg-1"
	cases := []struct {
		name     string
		override *uint32
		want     uint32
	}{
		{"package value 3 reaches max_children", nil, 3},
		{"domain override 5 beats the package value", ptrU32(5), 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ag := &fakeAgent{}
			dr := newFakeDomainRepo()
			pool := sitesTestPool("P1", "8.4")
			bound := "P1"
			dr.domains[sitesTestDomainA] = &models.Domain{ID: sitesTestDomainA, Name: "a.example.com", UserID: "u1", PHPPoolID: &bound, IsEnabled: true, PHPMaxChildren: tc.override}
			pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
			user := sitesTestUser()
			user.PackageID = &pkgID
			r := New(dr, &fakeUserRepo{users: map[string]*models.User{"u1": user}}, ag, slog.Default(), Config{}).WithPHPPools(pp)
			r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }
			r.WithPackages(&fakePackageRepoMin{pkgs: map[string]*models.HostingPackage{pkgID: {ID: pkgID, FpmSiteMaxChildren: 3}}})

			r.applyPHPPool(ctx, user, pool, true)

			call, ok := findAgentCall(ag, "php.pool.apply")
			require.True(t, ok)
			sites := call.params.(map[string]any)["sites"].([]map[string]any)
			require.Len(t, sites, 1)
			assert.Equal(t, tc.want, sites[0]["max_children"])
		})
	}

	t.Run("package DB error fails the apply", func(t *testing.T) {
		ag := &fakeAgent{}
		pool := sitesTestPool("P1", "8.4")
		pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
		user := sitesTestUser()
		user.PackageID = &pkgID
		r := New(newFakeDomainRepo(), &fakeUserRepo{users: map[string]*models.User{"u1": user}}, ag, slog.Default(), Config{}).WithPHPPools(pp)
		r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }
		r.WithPackages(dbErrPackageRepo{&fakePackageRepoMin{}})

		r.applyPHPPool(ctx, user, pool, true)

		_, ok := findAgentCall(ag, "php.pool.apply")
		assert.False(t, ok, "no apply when the package cannot be read")
		assert.Equal(t, "error", pp.pools["P1"].Status)
	})
}

func ptrU32(v uint32) *uint32 { return &v }

var _ repository.PackageRepository = dbErrPackageRepo{}
