package reconciler

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// sweepFixture is alice with one bound domain on a pool in the given status.
// The account socket is up; the site socket is up only when siteUp.
func sweepFixture(t *testing.T, status string, siteUp bool) (*Reconciler, *fakeAgent, *fakePHPPoolRepo) {
	t.Helper()
	name := "alice"
	agent := &fakeAgent{}
	dr := newFakeDomainRepo()
	ur := &fakeUserRepo{users: map[string]*models.User{"u1": {ID: "u1", Email: "alice@example.com", Username: &name}}}
	pool := &models.PHPPool{ID: "P1", UserID: "u1", PHPVersion: "8.4", PmMode: "ondemand", PmMaxChildren: 20, ProcessIdleTimeoutSeconds: 60, Status: status}
	pp := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{"P1": pool}}
	bound := "P1"
	dr.domains[sitesTestDomainA] = &models.Domain{ID: sitesTestDomainA, Name: "a.example.com", UserID: "u1", PHPPoolID: &bound, IsEnabled: true}
	r := New(dr, ur, agent, slog.New(slog.DiscardHandler), Config{Interval: time.Second}).WithPHPPools(pp)
	r.socketReady = func(_ context.Context, path string, _, _ time.Duration) bool {
		if path == "/run/php/jabali-alice/fpm.sock" {
			return true
		}
		return siteUp
	}
	return r, agent, pp
}

func applyCount(ag *fakeAgent) int {
	n := 0
	for _, c := range ag.calls {
		if c.method == "php.pool.apply" {
			n++
		}
	}
	return n
}

// GH #2680: a pool whose bound domain's site socket is gone is re-applied, for
// both active and ready pools (ready is the state a pool sits in after an apply
// that did not yet see the socket up).
func TestSweepReappliesPoolWithMissingSiteSocket(t *testing.T) {
	for _, status := range []string{"active", "ready"} {
		t.Run(status, func(t *testing.T) {
			r, ag, _ := sweepFixture(t, status, false)
			r.ReconcilePHPPools(context.Background())
			assert.Equal(t, 1, applyCount(ag))
		})
	}
}

func TestSweepLeavesPoolAloneWhenSiteSocketUp(t *testing.T) {
	r, ag, _ := sweepFixture(t, "ready", true)
	r.ReconcilePHPPools(context.Background())
	assert.Equal(t, 0, applyCount(ag))
}

// shortcut: the drift backoff is process-local; it resets on a panel restart.
// A site socket that never appears must not turn each tick into a reload.
func TestSweepBacksOffDriftApplies(t *testing.T) {
	r, ag, _ := sweepFixture(t, "active", false)
	r.ReconcilePHPPools(context.Background())
	r.ReconcilePHPPools(context.Background())
	assert.Equal(t, 1, applyCount(ag), "a second drift apply inside the backoff window is blocked")
}
