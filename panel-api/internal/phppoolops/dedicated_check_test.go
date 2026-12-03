package phppoolops_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
)

const dedDomainB = "01BX5ZZKBKACTAV9WEVGEMMVRY"

// Finding A: B holds the only dedicated master of the pool (20 workers: B takes
// 10, the account keeps 10). Enabling A, which has the lower domain ID, would
// take B's room: A is served first, and B falls back to a section. The check
// must refuse, naming B, and must not accept A.
func TestCheckDedicated_RefusesWhenItWouldRejectAnAcceptedSite(t *testing.T) {
	ag := &seqAgent{}
	a := dedDomain(dedDomainA, "a.example.com", false)
	b := dedDomain(dedDomainB, "b.example.com", true)
	deps := cpuDeps(ag, []models.Domain{a, b}, 100, &overrideLookup{})

	rej, err := phppoolops.CheckDedicated(context.Background(), deps, a, true, nil)
	require.NoError(t, err)
	require.NotNil(t, rej, "enabling A must be refused: it would push B out")
	assert.Equal(t, phppoolops.DedicatedNoRoom, rej.Code)
	assert.Contains(t, rej.Detail, "b.example.com")
	assert.Empty(t, ag.cmds, "a check never talks to the agent")
}

// Control: with no other dedicated site, the same enable is accepted.
func TestCheckDedicated_AcceptsWhenNoAcceptedSiteLosesRoom(t *testing.T) {
	ag := &seqAgent{}
	a := dedDomain(dedDomainA, "a.example.com", false)
	b := dedDomain(dedDomainB, "b.example.com", false)
	deps := cpuDeps(ag, []models.Domain{a, b}, 100, &overrideLookup{})

	rej, err := phppoolops.CheckDedicated(context.Background(), deps, a, true, nil)
	require.NoError(t, err)
	assert.Nil(t, rej)
}
