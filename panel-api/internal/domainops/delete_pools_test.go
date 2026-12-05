package domainops

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2680: a deleted domain's PHP pool section (and its socket) stayed in the
// owner's pool file until something else re-applied the pool, because the
// reconciler re-applies a live pool only when a socket is missing. A dedicated
// site's delete also left the account master on its reduced process.max.
// Delete now flips the owner's live pools to pending once the row is gone.

type fakePools struct {
	pools   []models.PHPPool
	listErr error
	listed  []string
	set     map[string]string
}

func (f *fakePools) ListByUserID(_ context.Context, userID string) ([]models.PHPPool, error) {
	f.listed = append(f.listed, userID)
	return f.pools, f.listErr
}

func (f *fakePools) SetStatus(_ context.Context, id, status string, _ *string) error {
	if f.set == nil {
		f.set = map[string]string{}
	}
	f.set[id] = status
	return nil
}

func poolsInEveryState() *fakePools {
	return &fakePools{pools: []models.PHPPool{
		{ID: "p-active", Status: "active"},
		{ID: "p-ready", Status: "ready"},
		{ID: "p-pending", Status: "pending"},
		{ID: "p-error", Status: "error"},
	}}
}

func TestDelete_MarksOwnersLivePoolsPending(t *testing.T) {
	pools := poolsInEveryState()
	d := DeleteDeps{Domains: &stubDomainsRepo{}, Agent: &selectiveAgent{}, Pools: pools, OwnerID: "u1"}

	if _, err := Delete(context.Background(), d, "dom1", "gone.example", false); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if strings.Join(pools.listed, ",") != "u1" {
		t.Fatalf("listed pools of %v, want the owner u1", pools.listed)
	}
	want := map[string]string{"p-active": "pending", "p-ready": "pending"}
	if len(pools.set) != len(want) || pools.set["p-active"] != "pending" || pools.set["p-ready"] != "pending" {
		t.Fatalf("status changes %v, want %v (pending/error pools are applied anyway)", pools.set, want)
	}
}

func TestDelete_RefusedDeleteLeavesPoolsAlone(t *testing.T) {
	pools := poolsInEveryState()
	d := DeleteDeps{Domains: &stubDomainsRepo{deleteErr: repository.ErrCannotDeletePanelPrimary}, Pools: pools, OwnerID: "u1"}

	if _, err := Delete(context.Background(), d, "dom1", "panel.example", false); !errors.Is(err, repository.ErrCannotDeletePanelPrimary) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if len(pools.listed) != 0 || len(pools.set) != 0 {
		t.Fatalf("a refused delete touched pools: listed=%v set=%v", pools.listed, pools.set)
	}
}

func TestDelete_PoolsNeedAnOwner(t *testing.T) {
	pools := poolsInEveryState()
	d := DeleteDeps{Domains: &stubDomainsRepo{}, Agent: &selectiveAgent{}, Pools: pools}

	if _, err := Delete(context.Background(), d, "dom1", "gone.example", false); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(pools.listed) != 0 || len(pools.set) != 0 {
		t.Fatalf("no owner given, yet pools were touched: listed=%v set=%v", pools.listed, pools.set)
	}
}

func TestDelete_PoolListFailureDoesNotFailTheDelete(t *testing.T) {
	pools := &fakePools{listErr: errors.New("db down")}
	d := DeleteDeps{Domains: &stubDomainsRepo{}, Agent: &selectiveAgent{}, Pools: pools, OwnerID: "u1"}

	if pending, err := Delete(context.Background(), d, "dom1", "gone.example", false); err != nil || pending {
		t.Fatalf("pending=%v err=%v — the row is gone and the teardown ran; a pool re-render failure must not fail the delete", pending, err)
	}
}

// The doors that delete one domain hand Delete the owner; the user-delete
// cascade must not: the user's pools go with the user, and a pending pool
// could be re-applied while the account is being torn down.
func TestDeleteDoors_ReapplyTheOwnersPools(t *testing.T) {
	doors := map[string]*regexp.Regexp{ // gofmt may align the field values
		"../api/domains.go":           regexp.MustCompile(`OwnerID:\s+domain\.UserID`),
		"../../cmd/server/cli_ops.go": regexp.MustCompile(`OwnerID:\s+d\.UserID`),
		"../ownershipops/tick.go":     regexp.MustCompile(`OwnerID:\s+d\.UserID`),
	}
	for p, want := range doors {
		if !want.MatchString(deleteDoorSource(t, p)) {
			t.Errorf("%s deletes a domain without %s: its pool section would stay until the next pool apply", p, want)
		}
	}
	if strings.Contains(deleteDoorSource(t, "../userops/userops_lifecycle.go"), "OwnerID") {
		t.Errorf("the user-delete cascade must not re-apply the pools of a user it is removing")
	}
}
