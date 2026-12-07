package reconciler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func mergedPoolCleanupFixture(t *testing.T, apply bool) (*Reconciler, *fakeAgent, []models.Domain) {
	t.Helper()
	agent := &fakeAgent{}
	username := "alice"
	user := &models.User{ID: "user-1", Username: &username}
	users := &fakeUserRepo{users: map[string]*models.User{user.ID: user}}
	domains := &fakeDomainRepo{domains: map[string]*models.Domain{}}
	status := "active"
	if apply {
		status = "pending"
	}
	pools := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{
		"pool-default": {ID: "pool-default", UserID: user.ID, PHPVersion: "8.6", Status: status, CreatedAt: time.Unix(1, 0)},
	}}
	r := New(domains, users, agent, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{Interval: time.Second}).WithPHPPools(pools)
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }
	return r, agent, []models.Domain{{ID: "domain-1", UserID: user.ID}}
}

func TestReconcilePHPPools_RemovesMergedVersionedFilesAfterVhostsRender(t *testing.T) {
	r, agent, domains := mergedPoolCleanupFixture(t, true)
	r.vhostPool.Store("domain-1", "pool-default")
	r.ReconcilePHPPools(context.Background())
	r.removeMergedPoolFiles(context.Background(), domains)
	remove := callsForMethod(agent, "php.pool.remove")
	require.Len(t, remove, 1)
	require.Equal(t, map[string]string{"username": "alice", "slug": "alice-php8.6"}, remove[0].params)
	require.Empty(t, r.mergedPoolSlugs)
}

func TestReconcilePHPPools_WaitsForStaleVhostBeforeMergedFilesRemoval(t *testing.T) {
	r, agent, domains := mergedPoolCleanupFixture(t, true)
	r.vhostPool.Store("domain-1", "deleted-versioned-row")
	r.ReconcilePHPPools(context.Background())
	r.removeMergedPoolFiles(context.Background(), domains)
	require.Zero(t, countMethod(agent, "php.pool.remove"), "a stale rendered pool ID must delay removal")
	r.vhostPool.Store("domain-1", "pool-default") // the later vhost render now uses a current row
	r.removeMergedPoolFiles(context.Background(), domains)
	require.Equal(t, 1, countMethod(agent, "php.pool.remove"))
}

func TestReconcilePHPPools_RetriesMergedFilesRemovalFailure(t *testing.T) {
	r, agent, domains := mergedPoolCleanupFixture(t, true)
	agent.set(func(f *fakeAgent) { f.errByMethod = map[string]error{"php.pool.remove": errors.New("remove failed")} })
	r.ReconcilePHPPools(context.Background())
	r.removeMergedPoolFiles(context.Background(), domains)
	require.Len(t, r.mergedPoolSlugs, 1)
	agent.set(func(f *fakeAgent) { f.errByMethod = nil })
	r.removeMergedPoolFiles(context.Background(), domains)
	require.Equal(t, 2, countMethod(agent, "php.pool.remove"))
	require.Empty(t, r.mergedPoolSlugs)
}

func TestReconcilePHPPools_NoApplyMeansNoMergedFilesRemoval(t *testing.T) {
	r, agent, domains := mergedPoolCleanupFixture(t, false)
	r.ReconcilePHPPools(context.Background())
	r.removeMergedPoolFiles(context.Background(), domains)
	require.Zero(t, countMethod(agent, "php.pool.remove"))
}

func TestRemoveMergedFilesDropsDeletedUser(t *testing.T) {
	r, agent, domains := mergedPoolCleanupFixture(t, false)
	r.mergedPoolSlugs = map[string]string{"deleted-user": "deleted-php8.6"}
	r.removeMergedPoolFiles(context.Background(), domains)
	require.Zero(t, countMethod(agent, "php.pool.remove"))
	require.NotContains(t, r.mergedPoolSlugs, "deleted-user")
}

func callsForMethod(agent *fakeAgent, method string) []fakeCall {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	var calls []fakeCall
	for _, call := range agent.calls {
		if call.method == method {
			calls = append(calls, call)
		}
	}
	return calls
}
