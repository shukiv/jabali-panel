package domainops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type appSecExclFake struct{ rows []models.CRSRuleExclusion }

func (f *appSecExclFake) List(context.Context) ([]models.CRSRuleExclusion, error) {
	return append([]models.CRSRuleExclusion(nil), f.rows...), nil
}
func (f *appSecExclFake) Create(_ context.Context, e *models.CRSRuleExclusion) error {
	f.rows = append(f.rows, *e)
	return nil
}
func (f *appSecExclFake) DeleteByID(context.Context, string) error { return repository.ErrNotFound }

type appSecModesFake struct{ rows []models.CRSHostMode }

func (m *appSecModesFake) List(context.Context) ([]models.CRSHostMode, error) {
	return append([]models.CRSHostMode(nil), m.rows...), nil
}

func appSecAgents(m *agent.MockClient) []appseccfg.OperatorApplyParams {
	var out []appseccfg.OperatorApplyParams
	for _, c := range m.Calls() {
		if c.Command != appseccfg.OperatorApplyVerb {
			continue
		}
		var p appseccfg.OperatorApplyParams
		_ = json.Unmarshal(c.Params, &p)
		out = append(out, p)
	}
	return out
}

func applyHosts(p appseccfg.OperatorApplyParams) []string {
	out := make([]string, 0, len(p.HostModes))
	for _, m := range p.HostModes {
		out = append(out, m.Host)
	}
	return out
}

// A delete with the AppSec hook wired re-renders the effective modes after the
// row is gone, so the next apply no longer carries the old domain's hosts.
func TestDelete_SyncsWafHostModes(t *testing.T) {
	ag := agent.NewMockClient().On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true})
	modes := &appSecModesFake{rows: []models.CRSHostMode{
		{Host: "gone.example.com", Mode: appseccfg.HostModeDetect},
		{Host: "www.gone.example.com", Mode: appseccfg.HostModeDetect},
	}}
	deps := appsecops.Deps{Agent: ag, Exclusions: &appSecExclFake{}, HostModes: modes}
	_, err := appsecops.Apply(context.Background(), deps)
	require.NoError(t, err)

	modes.rows = nil // the row (and its switch) is gone
	_, err = Delete(context.Background(), DeleteDeps{
		Domains:    &stubDomainsRepo{},
		AppSecSync: appsecops.HostSync(deps),
	}, "dom1", "gone.example.com", false)
	require.NoError(t, err)

	applied := appSecAgents(ag)
	require.Len(t, applied, 2, "the delete must trigger a re-render")
	require.Empty(t, applyHosts(applied[1]), "the deleted domain's hosts must be gone")
}

// A failing re-render never fails the delete. The re-added name then runs the
// create hook inline and drops the stale host before Create returns.
func TestDeleteAndReAdd_FailingApplyThenCreateSyncs(t *testing.T) {
	ag := agent.NewMockClient().On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true})
	modes := &appSecModesFake{rows: []models.CRSHostMode{
		{Host: "gone.example.com", Mode: appseccfg.HostModeDetect},
		{Host: "www.gone.example.com", Mode: appseccfg.HostModeDetect},
	}}
	deps := appsecops.Deps{Agent: ag, Exclusions: &appSecExclFake{}, HostModes: modes}
	_, err := appsecops.Apply(context.Background(), deps)
	require.NoError(t, err)

	modes.rows = nil
	ag.OnError(appseccfg.OperatorApplyVerb, errors.New("crowdsec reload failed"))
	var logs bytes.Buffer
	_, err = Delete(context.Background(), DeleteDeps{
		Domains:    &stubDomainsRepo{},
		AppSecSync: appsecops.HostSync(deps),
		Log:        slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}, "dom1", "gone.example.com", false)
	require.NoError(t, err, "a failed WAF re-render must not fail the delete")
	require.Contains(t, logs.String(), "appsec: re-rendering WAF host modes after delete of gone.example.com failed")

	ag.On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true})
	store := newCreateStore()
	var syncedBeforeReturn bool
	uname := "alice"
	owner := &models.User{ID: "u1", Username: &uname}
	res, err := Create(context.Background(), CreateDeps{
		Domains:   store,
		Users:     createOwners{"u1": owner},
		Ownership: ownershipPolicy{require: false},
	}, CreateHooks{AppSecSync: func(ctx context.Context, name string) error {
		syncedBeforeReturn = true
		return appsecops.SyncHost(ctx, deps, name)
	}}, CreateInput{OwnerID: "u1", Name: "gone.example.com"})
	require.NoError(t, err)
	require.True(t, syncedBeforeReturn, "the create hook must run before Create returns")
	require.False(t, res.Domain.WafDetect, "a re-added domain starts with waf_detect=false")

	applied := appSecAgents(ag)
	require.NotEmpty(t, applied)
	require.Empty(t, applyHosts(applied[len(applied)-1]), "the re-added domain must not render the old detect hosts")
}
