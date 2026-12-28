package reconciler

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// An account named like a system pool ("pma") gets no pool, slice or apply:
// one ERROR line names it and the agent is never called.
func TestReconcilePHPPools_SkipsAccountNamedLikeSystemPool(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	agent := &fakeAgent{}
	userRepo := &fakeUserRepo{users: map[string]*models.User{}}
	phpPoolRepo := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{}}
	name := "pma"
	userRepo.users["u1"] = &models.User{ID: "u1", Email: "pma@example.com", Username: &name}

	r := New(&fakeDomainRepo{domains: map[string]*models.Domain{}}, userRepo, agent, log, Config{Interval: time.Second}).
		WithPHPPools(phpPoolRepo)
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }

	r.ReconcilePHPPools(context.Background())

	require.Empty(t, agent.calls, "no agent call for a system pool name")
	require.Empty(t, phpPoolRepo.pools, "no pool row created")
	require.Equal(t, 1, strings.Count(buf.String(), "level=ERROR"), buf.String())
	require.Contains(t, buf.String(), "pma")
}
