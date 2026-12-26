package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// A rules push that wrote active.rules but left some pools on the old rules:
// the panel records the new SHA (the file is on disk, the healthy pools have
// it), marks each failed pool's row, tells the admin once, and leaves the retry
// to the pool reconciler.

const snufULID = "0123456789abcdefghjkmnpqrs"

type fakeSnufState struct {
	repository.SnuffleupagusRepository
	state models.SnuffleupagusState
}

func (f *fakeSnufState) GetState(context.Context) (*models.SnuffleupagusState, error) {
	s := f.state
	return &s, nil
}

func (f *fakeSnufState) ListOverrides(context.Context) ([]models.SnuffleupagusRuleOverride, error) {
	return nil, nil
}

func (f *fakeSnufState) UpdateState(_ context.Context, mode models.SnuffleupagusMode, at *time.Time, sha *string) error {
	f.state.Mode, f.state.LastAppliedAt, f.state.LastAppliedSha256 = mode, at, sha
	return nil
}

type recNotifier struct{ envs []notifications.Envelope }

func (n *recNotifier) Publish(_ context.Context, e notifications.Envelope) (string, error) {
	n.envs = append(n.envs, e)
	return "1", nil
}

type snufFixture struct {
	rec   *SnuffleupagusReconciler
	ag    *fakeAgent
	pools *fakePHPPoolRepo
	notif *recNotifier
	state *fakeSnufState
}

// newSnufFixture: alice has a default pool (P1) and a 8.2 pool (P2); bob has a
// default pool (P3). The agent answers with response.
func newSnufFixture(t *testing.T, response any) *snufFixture {
	t.Helper()
	raw, err := json.Marshal(response)
	require.NoError(t, err)
	dir := t.TempDir()
	prev := snufActiveRulesPath
	snufActiveRulesPath = filepath.Join(t.TempDir(), "active.rules")
	t.Cleanup(func() { snufActiveRulesPath = prev })

	alice, bob := "alice", "bob"
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pools := &fakePHPPoolRepo{pools: map[string]*models.PHPPool{
		"P1": {ID: "P1", UserID: "u1", PHPVersion: "8.4", Status: "active", CreatedAt: base},
		"P2": {ID: "P2", UserID: "u1", PHPVersion: "8.2", Status: "active", CreatedAt: base.Add(time.Hour)},
		"P3": {ID: "P3", UserID: "u2", PHPVersion: "8.4", Status: "active", CreatedAt: base},
	}}
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{"snuffleupagus.apply_rules": raw}}
	f := &snufFixture{
		ag: ag, pools: pools, notif: &recNotifier{},
		state: &fakeSnufState{state: models.SnuffleupagusState{Mode: models.SnuffleupagusModeEnforce}},
	}
	f.rec = &SnuffleupagusReconciler{
		Repo: f.state, Agent: ag, BundleDir: dir,
		Users: &fakeUserRepo{users: map[string]*models.User{
			"u1": {ID: "u1", Username: &alice}, "u2": {ID: "u2", Username: &bob},
		}},
		Pools:  pools,
		Notify: f.notif,
	}
	return f
}

func (f *snufFixture) reconcile(t *testing.T) error {
	t.Helper()
	// The rendered header carries the time to the second: stay inside one.
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second + 50*time.Millisecond)))
	return f.rec.Reconcile(context.Background())
}

func (f *snufFixture) applyCalls() int {
	n := 0
	for _, c := range f.ag.calls {
		if c.method == "snuffleupagus.apply_rules" {
			n++
		}
	}
	return n
}

func applyResponse(failed map[string]string, okUnits ...string) map[string]any {
	pools := []map[string]any{}
	for _, u := range okUnits {
		pools = append(pools, map[string]any{"unit": u, "ok": true})
	}
	n := 0
	for u, d := range failed {
		pools = append(pools, map[string]any{"unit": u, "ok": false, "detail": d})
		n++
	}
	return map[string]any{"sha256": strings.Repeat("a", 64), "failed": n, "pools": pools}
}

func TestSnufApplyOneFailingPoolMarksItsRowAndNotifiesOnce(t *testing.T) {
	f := newSnufFixture(t, applyResponse(
		map[string]string{"jabali-fpm@alice-php8.2.service": "php-fpm config test failed: ERROR: [pool x] bad\nsecond line"},
		"jabali-fpm@alice.service", "jabali-fpm@bob.service"))
	require.NoError(t, f.reconcile(t))

	require.NotNil(t, f.state.state.LastAppliedSha256, "the new SHA is recorded: the file is on disk")
	assert.Equal(t, "error", f.pools.pools["P2"].Status)
	require.NotNil(t, f.pools.pools["P2"].LastError)
	assert.Equal(t, "security rules not applied: php-fpm config test failed: ERROR: [pool x] bad", *f.pools.pools["P2"].LastError)
	assert.Equal(t, "active", f.pools.pools["P1"].Status)
	assert.Equal(t, "active", f.pools.pools["P3"].Status)
	assert.Nil(t, f.pools.pools["P1"].LastError)

	require.Len(t, f.notif.envs, 1)
	e := f.notif.envs[0]
	assert.Equal(t, "reconciler.error", e.EventKind)
	assert.Equal(t, "PHP Defense rules not applied to 1 PHP pool(s)", e.Title)
	assert.Contains(t, e.Body, "jabali-fpm@alice-php8.2.service")
	assert.Contains(t, e.Body, "see the PHP pools page")
	assert.NotContains(t, e.Body, "second line")
}

func TestSnufApplyNoFailureNoNotificationNoRowChange(t *testing.T) {
	f := newSnufFixture(t, applyResponse(nil, "jabali-fpm@alice.service", "jabali-fpm@alice-php8.2.service", "jabali-fpm@bob.service"))
	require.NoError(t, f.reconcile(t))
	require.NotNil(t, f.state.state.LastAppliedSha256)
	assert.Empty(t, f.notif.envs)
	for id, p := range f.pools.pools {
		assert.Equal(t, "active", p.Status, id)
		assert.Nil(t, p.LastError, id)
	}
}

// With the SHA recorded and the file on disk, the next pass calls no agent
// command: the healthy pools are not reloaded again.
func TestSnufApplyNextPassMakesNoAgentCall(t *testing.T) {
	f := newSnufFixture(t, applyResponse(
		map[string]string{"jabali-fpm@bob.service": "boom"}, "jabali-fpm@alice.service"))
	require.NoError(t, f.reconcile(t))
	require.Equal(t, 1, f.applyCalls())
	// The agent wrote the file it was sent.
	var sent struct {
		Body string `json:"body"`
	}
	raw, err := json.Marshal(f.ag.calls[0].params)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &sent))
	require.NoError(t, os.WriteFile(snufActiveRulesPath, []byte(sent.Body), 0o644))

	require.NoError(t, f.rec.Reconcile(context.Background()))
	assert.Equal(t, 1, f.applyCalls(), "an unchanged push must not reload every pool again")
	assert.Len(t, f.notif.envs, 1)
}

func TestSnufApplyFailingSystemPoolIsNamedNotMapped(t *testing.T) {
	f := newSnufFixture(t, applyResponse(
		map[string]string{"jabali-fpm@pma.service": "exit status 1: Job failed"}, "jabali-fpm@alice.service"))
	require.NoError(t, f.reconcile(t))
	for id, p := range f.pools.pools {
		assert.Equal(t, "active", p.Status, "row %s must not be touched", id)
		assert.Nil(t, p.LastError, id)
	}
	require.Len(t, f.notif.envs, 1)
	assert.Equal(t, "PHP Defense rules not applied to 1 PHP pool(s)", f.notif.envs[0].Title)
	assert.Contains(t, f.notif.envs[0].Body, "system pool pma: security rules not applied: exit status 1: Job failed")
}

// The contract fixture: one versioned pool and the system pool fail.
func TestSnufApplyReadsTheContractFixture(t *testing.T) {
	raw, err := os.ReadFile("../agent/testdata/snuffleupagus_apply_rules_response.json")
	require.NoError(t, err)
	f := newSnufFixture(t, json.RawMessage(raw))
	require.NoError(t, f.reconcile(t))
	assert.Equal(t, "error", f.pools.pools["P2"].Status)
	assert.Equal(t, "active", f.pools.pools["P1"].Status)
	require.Len(t, f.notif.envs, 1)
	assert.Equal(t, "PHP Defense rules not applied to 2 PHP pool(s)", f.notif.envs[0].Title)
	assert.Contains(t, f.notif.envs[0].Body, "system pool pma: security rules not applied: exit status 1: Job failed")
}

// Every slug kind reaches its row: the default pool (slug = username), a
// versioned pool, and a dedicated master of either.
func TestSnufApplyMapsEverySlugKindToItsRow(t *testing.T) {
	for _, tc := range []struct{ unit, row string }{
		{"jabali-fpm@alice.service", "P1"},
		{"jabali-fpm@alice-php8.2.service", "P2"},
		{"jabali-fpm@alice-s" + snufULID + ".service", "P1"},
		{"jabali-fpm@alice-php8.2-s" + snufULID + ".service", "P2"},
		{"jabali-fpm@bob.service", "P3"},
	} {
		t.Run(tc.unit, func(t *testing.T) {
			f := newSnufFixture(t, applyResponse(map[string]string{tc.unit: "bad"}))
			require.NoError(t, f.reconcile(t))
			for id, p := range f.pools.pools {
				if id == tc.row {
					assert.Equal(t, "error", p.Status, id)
				} else {
					assert.Equal(t, "active", p.Status, id)
				}
			}
		})
	}
}

// The detail is the first line, cut at 200 bytes, in the row and the notice.
func TestSnufApplyDetailIsFirstLineAtMost200Bytes(t *testing.T) {
	long := strings.Repeat("x", 500)
	f := newSnufFixture(t, applyResponse(
		map[string]string{"jabali-fpm@alice.service": long + "\nsecond"}, "jabali-fpm@bob.service"))
	require.NoError(t, f.reconcile(t))
	le := *f.pools.pools["P1"].LastError
	assert.Equal(t, "security rules not applied: "+long[:200], le)
	assert.NotContains(t, f.notif.envs[0].Body, long[:201])
	assert.NotContains(t, f.notif.envs[0].Body, "second")
}

// The notice lists at most 10 units.
func TestSnufApplyNoticeListsAtMostTenUnits(t *testing.T) {
	failed := map[string]string{}
	for _, u := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		failed["jabali-fpm@"+u+"x.service"] = "bad"
	}
	f := newSnufFixture(t, applyResponse(failed))
	require.NoError(t, f.reconcile(t))
	require.Len(t, f.notif.envs, 1)
	assert.Equal(t, "PHP Defense rules not applied to 12 PHP pool(s)", f.notif.envs[0].Title)
	assert.Equal(t, 10, strings.Count(f.notif.envs[0].Body, "jabali-fpm@"))
}

// An error before or during the write: nothing is recorded, nothing is marked.
func TestSnufApplyAgentErrorRecordsNothing(t *testing.T) {
	f := newSnufFixture(t, applyResponse(nil))
	f.ag.errByMethod = map[string]error{"snuffleupagus.apply_rules": errors.New("write failed")}
	require.Error(t, f.reconcile(t))
	assert.Nil(t, f.state.state.LastAppliedSha256)
	assert.Empty(t, f.notif.envs)
}

// A row marked by the push is retried by the pool reconciler, which restarts
// the pool through the gate and clears the mark.
func TestSnufApplyFailedRowIsRetriedAndClearedByThePoolPass(t *testing.T) {
	f := newSnufFixture(t, applyResponse(
		map[string]string{"jabali-fpm@alice-php8.2.service": "bad"}, "jabali-fpm@alice.service"))
	require.NoError(t, f.reconcile(t))
	require.Equal(t, "error", f.pools.pools["P2"].Status)
	require.NotNil(t, f.pools.pools["P2"].LastError)

	user := sitesTestUser()
	pool := f.pools.pools["P2"]
	r := New(newFakeDomainRepo(), &fakeUserRepo{users: map[string]*models.User{"u1": user}},
		&fakeAgent{}, slog.Default(), Config{}).WithPHPPools(f.pools)
	r.socketReady = func(context.Context, string, time.Duration, time.Duration) bool { return true }

	require.True(t, r.poolNeedsApply(context.Background(), user, pool, false, nil), "an error pool is re-applied by the pool pass")
	r.applyPHPPool(context.Background(), user, pool, false)

	assert.Equal(t, "active", f.pools.pools["P2"].Status)
	assert.Nil(t, f.pools.pools["P2"].LastError)
}
