package phppoolops_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
)

// seqAgent records every command in order, with its params.
type seqAgent struct {
	cmds   []string
	params []map[string]any
}

func (a *seqAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	a.cmds = append(a.cmds, command)
	m, _ := params.(map[string]any)
	a.params = append(a.params, m)
	return nil, nil
}

const dedDomainA = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

func dedDeps(ag *seqAgent, domains []models.Domain) phppoolops.ReconcileDeps {
	return phppoolops.ReconcileDeps{
		Agent:     ag,
		Users:     &fakeUsers{user: &models.User{ID: "U1", Username: username("alice")}},
		Overrides: &fakeOverrides{},
		Pools:     &fakePools{list: []models.PHPPool{{ID: "P1", UserID: "U1", PHPVersion: "8.4", PmMaxChildren: 20}}},
		Domains:   &fakeDomainLister{domains: domains},
	}
}

func dedPool() models.PHPPool {
	return models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.4", PmMode: "ondemand", PmMaxChildren: 20, ProcessIdleTimeoutSeconds: 60}
}

func dedDomain(id, name string, dedicated bool) models.Domain {
	bound := "P1"
	return models.Domain{ID: id, Name: name, PHPPoolID: &bound, IsEnabled: true, PHPDedicated: dedicated}
}

// The CPU cap is written before the master starts, so it never runs uncapped.
func TestApplyDedicated_CPUCapBeforeApplyAndShape(t *testing.T) {
	ag := &seqAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	ready, err := phppoolops.ApplyDedicated(context.Background(), dedDeps(ag, []models.Domain{dom}), dedPool(), dom, 50, nil)
	require.NoError(t, err)
	assert.True(t, ready, "no socket check means ready")
	require.Equal(t, []string{"php.pool.cpu", "php.pool.apply"}, ag.cmds)

	cpu := ag.params[0]
	assert.Equal(t, "alice", cpu["username"])
	masters := cpu["masters"].([]map[string]any)
	require.Len(t, masters, 1)
	assert.Equal(t, uint32(50), masters[0]["cpu_quota_percent"])

	apply := ag.params[1]
	assert.Equal(t, "alice-s01arz3ndektsv4rrffq69g5fav", apply["slug"])
	assert.Equal(t, true, apply["additive"])
	assert.Equal(t, "ondemand", apply["pm_mode"])
	// Alone in the account, the one dedicated site takes half the pool (10).
	assert.Equal(t, uint32(10), apply["pm_max_children"])
	assert.Equal(t, uint32(10), apply["process_max"])
	assert.Equal(t, []map[string]any{}, apply["sites"])
}

// Hardening keys come from the same base as the account pool.
func TestApplyDedicated_CarriesTheAccountHardening(t *testing.T) {
	ag := &seqAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	_, err := phppoolops.ApplyDedicated(context.Background(), dedDeps(ag, []models.Domain{dom}), dedPool(), dom, 50, nil)
	require.NoError(t, err)
	apply := ag.params[1]
	for _, k := range []string{"username", "php_version", "admin_values", "admin_flags", "extra_extensions", "xdebug_enabled", "process_idle_timeout_seconds"} {
		assert.Contains(t, apply, k, "dedicated payload must carry %s", k)
	}
}

// Decision 2: a dedicated domain that would push the account below the floor
// gets no master. Nothing is sent to the agent.
func TestApplyDedicated_NoRoomForFloor(t *testing.T) {
	ag := &seqAgent{}
	a := dedDomain(dedDomainA, "a.example.com", true)
	b := dedDomain("01BX5ZZKBKACTAV9WEVGEMMVRY", "b.example.com", true)
	// A takes 10 of 20; B would leave 0 for the account (floor 4).
	_, err := phppoolops.ApplyDedicated(context.Background(), dedDeps(ag, []models.Domain{a, b}), dedPool(), b, 50, nil)
	assert.True(t, errors.Is(err, phppoolops.ErrNoDedicatedRoom), "got %v", err)
	assert.Empty(t, ag.cmds, "no agent call when the master cannot fit")
}

// The socket is waited for; when it never comes up the master is not ready and
// the caller keeps the section (createDomainOnAgent prefers the dedicated
// socket only when it is ready).
func TestApplyDedicated_SocketNotReady(t *testing.T) {
	ag := &seqAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	ready, err := phppoolops.ApplyDedicated(context.Background(), dedDeps(ag, []models.Domain{dom}), dedPool(), dom, 50,
		func(string) bool { return false })
	require.NoError(t, err)
	assert.False(t, ready)
}

// Decision 1: the cap must be inside the account's quota; the agent rejects
// anything outside it, and the panel rejects it earlier via DedicatedCPUPercent.
func TestDedicatedCPUPercentIsTheOnlyCapSource(t *testing.T) {
	v, err := phppoolops.DedicatedCPUPercent(80, nil)
	require.NoError(t, err)
	assert.Equal(t, uint32(40), v)
}

// applyFailAgent records like seqAgent, but php.pool.apply fails.
type applyFailAgent struct{ seqAgent }

func (a *applyFailAgent) Call(ctx context.Context, command string, params any) (json.RawMessage, error) {
	raw, err := a.seqAgent.Call(ctx, command, params)
	if command == "php.pool.apply" {
		return nil, errors.New("apply failed")
	}
	return raw, err
}

// Finding D: the cpu drop-in is written before the apply, and nothing else lists
// it when the apply fails. The failed start is removed (php.pool.remove), and
// the original apply error is returned.
func TestApplyDedicated_FailedApplyRemovesTheMaster(t *testing.T) {
	ag := &applyFailAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	deps := dedDeps(&seqAgent{}, []models.Domain{dom})
	deps.Agent = ag
	_, err := phppoolops.ApplyDedicated(context.Background(), deps, dedPool(), dom, 50, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "apply failed")
	require.Equal(t, []string{"php.pool.cpu", "php.pool.apply", "php.pool.remove"}, ag.cmds)
	assert.Equal(t, "alice", ag.params[2]["username"])
	assert.Equal(t, "alice-s01arz3ndektsv4rrffq69g5fav", ag.params[2]["slug"])
}
