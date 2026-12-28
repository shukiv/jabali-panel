package reconciler

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestReconcileGroupSweep_SendsNonAdminsAndIsGated(t *testing.T) {
	str := func(s string) *string { return &s }
	users := &fakeUserRepo{users: map[string]*models.User{
		"1": {ID: "1", Username: str("alice")},
		"2": {ID: "2", Username: str("bob")},
		"3": {ID: "3", Username: str("root-admin"), IsAdmin: true},
		"4": {ID: "4"}, // no linux account
	}}
	a := &stubAgent{}
	clock := time.Unix(1_000_000, 0)
	r := &Reconciler{users: users, agent: a, log: slog.Default(), groupSweepNow: func() time.Time { return clock }}

	r.reconcileGroupSweep(context.Background())
	if len(a.calls) != 1 || a.calls[0].Command != "user.group_sweep" {
		t.Fatalf("calls = %+v", a.calls)
	}
	b, _ := json.Marshal(a.calls[0].Params)
	var got struct{ Usernames []string }
	_ = json.Unmarshal(b, &got)
	if want := []string{"alice", "bob"}; !reflect.DeepEqual(got.Usernames, want) {
		t.Fatalf("usernames = %v, want %v", got.Usernames, want)
	}

	clock = clock.Add(14 * time.Minute)
	r.reconcileGroupSweep(context.Background())
	if len(a.calls) != 1 {
		t.Fatalf("ran inside the 15-minute window: %d calls", len(a.calls))
	}
	clock = clock.Add(2 * time.Minute)
	r.reconcileGroupSweep(context.Background())
	if len(a.calls) != 2 {
		t.Fatalf("did not run after the window: %d calls", len(a.calls))
	}
}
