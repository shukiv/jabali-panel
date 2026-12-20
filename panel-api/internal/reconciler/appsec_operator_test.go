package reconciler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type opExcl struct {
	rows []models.CRSRuleExclusion
	err  error
}

func (o *opExcl) List(context.Context) ([]models.CRSRuleExclusion, error) {
	return append([]models.CRSRuleExclusion(nil), o.rows...), o.err
}
func (o *opExcl) Create(context.Context, *models.CRSRuleExclusion) error { return nil }
func (o *opExcl) DeleteByID(context.Context, string) error               { return repository.ErrNotFound }

type opModes struct {
	rows []models.CRSHostMode
	err  error
}

func (o *opModes) List(context.Context) ([]models.CRSHostMode, error) {
	return append([]models.CRSHostMode(nil), o.rows...), o.err
}

func opApplyCalls(m *agent.MockClient) int {
	n := 0
	for _, c := range m.Calls() {
		if c.Command == appseccfg.OperatorApplyVerb {
			n++
		}
	}
	return n
}

// The projection applies on the first tick, never while the desired state is
// unchanged, and re-applies after a change or a failure.
func TestReconcileAppSecOperator_AppliesOnChangeOnly(t *testing.T) {
	m := agent.NewMockClient().On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true})
	excl := &opExcl{}
	modes := &opModes{rows: []models.CRSHostMode{{ID: "s1", Host: "shop.example", Mode: appseccfg.HostModeDetect}}}
	r := New(nil, nil, m, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{})
	r.WithAppSecOperator(appsecops.Deps{Agent: m, Exclusions: excl, HostModes: modes})
	ctx := context.Background()

	r.reconcileAppSecOperator(ctx)
	require.Equal(t, 1, opApplyCalls(m), "the first tick after boot applies once")

	r.reconcileAppSecOperator(ctx)
	require.Equal(t, 1, opApplyCalls(m), "nothing is sent while the state is unchanged")

	modes.rows = append(modes.rows, models.CRSHostMode{ID: "s2", Host: "blog.example", Mode: appseccfg.HostModeDetect})
	r.reconcileAppSecOperator(ctx)
	require.Equal(t, 2, opApplyCalls(m), "a state change re-applies")

	modes.rows = append(modes.rows, models.CRSHostMode{ID: "s3", Host: "wiki.example", Mode: appseccfg.HostModeDetect})
	m.OnError(appseccfg.OperatorApplyVerb, errors.New("agent down"))
	r.reconcileAppSecOperator(ctx)
	require.Equal(t, 3, opApplyCalls(m), "the changed state is attempted")

	m.On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true})
	r.reconcileAppSecOperator(ctx)
	require.Equal(t, 4, opApplyCalls(m), "a failed apply is retried on the next tick with the same state")
}

func TestReconcileAppSecOperator_ExpiryChangesProjection(t *testing.T) {
	oldNow := appSecOperatorNow
	t.Cleanup(func() { appSecOperatorNow = oldNow })
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	appSecOperatorNow = func() time.Time { return now }
	expires := now.Add(time.Minute)
	m := agent.NewMockClient().On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true})
	excl := &opExcl{rows: []models.CRSRuleExclusion{{ID: "e1", Host: "example.com", URIPrefix: "/x/", RuleID: "932130", ExpiresAt: &expires}}}
	r := New(nil, nil, m, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{})
	r.WithAppSecOperator(appsecops.Deps{Agent: m, Exclusions: excl, HostModes: &opModes{}})
	r.reconcileAppSecOperator(context.Background())
	require.Equal(t, 1, opApplyCalls(m))
	now = expires.Add(time.Second)
	r.reconcileAppSecOperator(context.Background())
	require.Equal(t, 2, opApplyCalls(m), "expiry removes the row from the hash projection and triggers one apply")
	r.reconcileAppSecOperator(context.Background())
	require.Equal(t, 2, opApplyCalls(m), "unchanged expired projection does not apply again")
}

func TestReconcileAppSecOperator_HashesConditionAndLoginGate(t *testing.T) {
	m := agent.NewMockClient().On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true})
	excl := &opExcl{rows: []models.CRSRuleExclusion{{ID: "e1", Host: "example.com", URIPrefix: "/x/", RuleID: "932130", UserAgent: "Agent/1"}}}
	r := New(nil, nil, m, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{})
	r.WithAppSecOperator(appsecops.Deps{Agent: m, Exclusions: excl, HostModes: &opModes{}})
	r.reconcileAppSecOperator(context.Background())
	require.Equal(t, 1, opApplyCalls(m))

	excl.rows[0].UserAgent = "Agent/2"
	r.reconcileAppSecOperator(context.Background())
	require.Equal(t, 2, opApplyCalls(m), "a changed User-Agent condition changes the wire projection")

	excl.rows[0].UserAgent = ""
	excl.rows[0].WPLoginOnly = true
	r.reconcileAppSecOperator(context.Background())
	require.Equal(t, 3, opApplyCalls(m), "a changed login gate changes the wire projection")
}
