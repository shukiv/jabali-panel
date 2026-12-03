package main

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// pendingRecorder serves a fixed pool list and records the status flips.
type pendingRecorder struct {
	repository.PHPPoolRepository
	pools []models.PHPPool
	flips map[string]string
}

func (r *pendingRecorder) ListAll(context.Context, repository.ListOptions) ([]models.PHPPool, int64, error) {
	return r.pools, int64(len(r.pools)), nil
}

func (r *pendingRecorder) SetStatus(_ context.Context, id, status string, _ *string) error {
	if r.flips == nil {
		r.flips = map[string]string{}
	}
	r.flips[id] = status
	return nil
}

// GH #2680: a ready pool (a settings save leaves it there) is re-applied like an
// active one, so every pool gets its site sections on the first update.
func TestMarkActivePoolsPendingFlipsReadyPools(t *testing.T) {
	repo := &pendingRecorder{pools: []models.PHPPool{
		{ID: "a", Status: "active"},
		{ID: "r", Status: "ready"},
		{ID: "p", Status: "pending"},
		{ID: "e", Status: "error"},
	}}
	n, err := markActivePoolsPending(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("flipped %d pools, want 2 (active and ready)", n)
	}
	if repo.flips["a"] != "pending" || repo.flips["r"] != "pending" {
		t.Errorf("flips = %v, want active and ready to become pending", repo.flips)
	}
	if _, ok := repo.flips["p"]; ok {
		t.Errorf("a pending pool must not be re-marked (flips = %v)", repo.flips)
	}
	if _, ok := repo.flips["e"]; ok {
		t.Errorf("an error pool must not be re-marked (flips = %v)", repo.flips)
	}
}
