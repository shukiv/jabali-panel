package reconciler

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	dedDomA  = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	dedDomB  = "01BX5ZZKBKACTAV9WEVGEMMVRY"
	dedSockA = "/run/php/jabali-alice-s01arz3ndektsv4rrffq69g5fav/fpm.sock"
	dedSectA = "/run/php/jabali-alice/s-01arz3ndektsv4rrffq69g5fav.sock"
)

// dedPkgs is a package repo with no site cap set.
type dedPkgs struct{ repository.PackageRepository }

func (dedPkgs) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return &models.HostingPackage{ID: "pkg"}, nil
}

// dedOverrides has no override rows.
type dedOverrides struct {
	repository.UserLimitOverrideRepository
}

func (dedOverrides) FindByUserID(context.Context, string) (*models.UserLimitOverride, error) {
	return nil, repository.ErrNotFound
}

func dedReconciler(t *testing.T, ag *fakeAgent, doms ...*models.Domain) (*Reconciler, *fakeDomainRepo, *fakePHPPoolRepo) {
	t.Helper()
	dr := newFakeDomainRepo()
	for _, d := range doms {
		dr.domains[d.ID] = d
	}
	pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": sitesTestPool("P1", "8.4")}}
	r := New(dr, &fakeUserRepo{users: map[string]*models.User{"u1": sitesTestUser()}}, ag, slog.Default(), Config{}).
		WithPHPPools(pp).WithPackages(dedPkgs{}).WithLimitOverrides(dedOverrides{})
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return false }
	return r, dr, pp
}

func dedDomain(id, name string) *models.Domain {
	bound := "P1"
	return &models.Domain{ID: id, Name: name, UserID: "u1", DocRoot: "/home/alice/public_html", PHPPoolID: &bound, IsEnabled: true, PHPDedicated: true}
}

// Decision 4: a dedicated domain's vhost moves to its own master socket once it
// is up; until then the section-or-nothing logic stays. The socket the last
// successful domain.create sent is remembered (vhostSocket).
func TestCreateDomainOnAgentDedicatedSocket(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		ready bool
		want  string
	}{{"master up", true, dedSockA}, {"master not up", false, ""}} {
		t.Run(tc.name, func(t *testing.T) {
			ag := &fakeAgent{}
			dom := dedDomain(dedDomA, "a.example.com")
			r, _, _ := dedReconciler(t, ag, dom)
			r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
				return tc.ready && path == dedSockA
			}

			r.createDomainOnAgent(ctx, dom, false)

			call, ok := findAgentCall(ag, "domain.create")
			require.True(t, ok)
			assert.Equal(t, tc.want, call.params.(map[string]any)["fpm_site_socket"])
			got, ok := r.vhostSocket.Load(dedDomA)
			require.True(t, ok, "the sent socket is remembered")
			if tc.ready {
				assert.Equal(t, dedSockA, got)
			} else {
				assert.Equal(t, "/run/php/jabali-alice/fpm.sock", got)
			}
		})
	}
}

// A dedicated domain the pool split rejects (no room under the account floor)
// never gets its master socket: it stays a section.
func TestCreateDomainOnAgentRejectedDedicatedStaysSection(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	a := dedDomain(dedDomA, "a.example.com")
	b := dedDomain(dedDomB, "b.example.com")
	r, _, _ := dedReconciler(t, ag, a, b)
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool { return true }

	r.createDomainOnAgent(ctx, b, false) // A takes the room first (ID order)

	call, ok := findAgentCall(ag, "domain.create")
	require.True(t, ok)
	got := call.params.(map[string]any)["fpm_site_socket"]
	assert.NotEqual(t, "/run/php/jabali-alice-s01bx5zzkbkactav9wevgemmvry/fpm.sock", got)
}

// Decision 4 drift: a dedicated site whose vhost already moved to its master
// still has its section socket; the account must re-apply so the section leaves.
func TestActivePoolSocketMissingSectionLingersAfterMove(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	dom := dedDomain(dedDomA, "a.example.com")
	r, _, _ := dedReconciler(t, ag, dom)
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
		return path == dedSectA || path == "/run/php/jabali-alice/fpm.sock"
	}
	r.vhostSocket.Store(dedDomA, dedSockA)
	pool := sitesTestPool("P1", "8.4")
	pool.Status = "active"

	assert.True(t, r.activePoolSocketMissing(ctx, sitesTestUser(), pool, true, []models.Domain{*dom}))
}

// Decision 4: once the section is gone, a moved dedicated site counts as
// present; its missing section socket is not a missing socket.
func TestActivePoolSocketMissingIgnoresGoneSectionOfMovedSite(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	dom := dedDomain(dedDomA, "a.example.com")
	r, _, _ := dedReconciler(t, ag, dom)
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
		return path == "/run/php/jabali-alice/fpm.sock"
	}
	r.vhostSocket.Store(dedDomA, dedSockA)
	pool := sitesTestPool("P1", "8.4")
	pool.Status = "active"

	assert.False(t, r.activePoolSocketMissing(ctx, sitesTestUser(), pool, true, []models.Domain{*dom}))
}

// Finding G: a drift re-apply (a dedicated vhost moved, its section still up)
// has its own 60 s backoff, so the section leaves within about a tick. The
// missing-socket trigger keeps its 5 min backoff.
func TestPoolNeedsApplyDriftBackoffIsOneMinute(t *testing.T) {
	ctx := context.Background()
	ag := &fakeAgent{}
	dom := dedDomain(dedDomA, "a.example.com")
	r, _, _ := dedReconciler(t, ag, dom)
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
		return path == dedSectA || path == "/run/php/jabali-alice/fpm.sock"
	}
	r.vhostSocket.Store(dedDomA, dedSockA)
	pool := sitesTestPool("P1", "8.4")
	pool.Status = "active"
	user := sitesTestUser()
	domains := []models.Domain{*dom}

	r.poolAppliedAt.Store(pool.ID, time.Now().Add(-10*time.Second))
	assert.False(t, r.poolNeedsApply(ctx, user, pool, true, domains), "applied 10 s ago: still in the drift backoff")
	r.poolAppliedAt.Store(pool.ID, time.Now().Add(-61*time.Second))
	assert.True(t, r.poolNeedsApply(ctx, user, pool, true, domains), "applied 61 s ago: the drift re-apply runs")

	// The missing-socket trigger still waits the full 5 min.
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool { return path == dedSectA }
	r.poolAppliedAt.Store(pool.ID, time.Now().Add(-61*time.Second))
	assert.False(t, r.poolNeedsApply(ctx, user, pool, true, domains), "missing account socket: 5 min backoff, not 1")
	r.poolAppliedAt.Store(pool.ID, time.Now().Add(-6*time.Minute))
	assert.True(t, r.poolNeedsApply(ctx, user, pool, true, domains))
}
