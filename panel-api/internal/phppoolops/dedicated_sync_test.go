package phppoolops_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// overrideLookup returns a fixed override row, or the given error.
type overrideLookup struct {
	repository.UserLimitOverrideRepository
	row *models.UserLimitOverride
	err error
}

func (o *overrideLookup) FindByUserID(context.Context, string) (*models.UserLimitOverride, error) {
	if o.err != nil {
		return nil, o.err
	}
	if o.row == nil {
		return nil, repository.ErrNotFound
	}
	return o.row, nil
}

func cpuDeps(ag *seqAgent, domains []models.Domain, pkgCPU uint32, lo repository.UserLimitOverrideRepository) phppoolops.ReconcileDeps {
	pkgID := "pkg-1"
	deps := dedDeps(ag, domains)
	deps.Users = &fakeUsers{user: &models.User{ID: "U1", Username: username("alice"), PackageID: &pkgID}}
	deps.Packages = &fakePackages{pkg: &models.HostingPackage{CPUQuotaPercent: pkgCPU}}
	deps.LimitOverrides = lo
	return deps
}

// Decision 1: the default cap is half the EFFECTIVE quota (the override wins
// over the package), and the one dedicated site that fits gets its master.
func TestEffectiveQuotaFollowsTheOverride(t *testing.T) {
	ag := &seqAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	deps := cpuDeps(ag, []models.Domain{dom}, 100, &overrideLookup{row: &models.UserLimitOverride{CPUQuotaPercent: u32p(60)}})

	eff, err := phppoolops.EffectiveCPUQuota(context.Background(), deps, "U1")
	require.NoError(t, err)
	assert.Equal(t, uint32(60), eff, "override wins over the package")

	require.NoError(t, phppoolops.ApplyDedicatedForPool(context.Background(), deps, dedPool(), nil))
	require.NotEmpty(t, ag.cmds)
	assert.Equal(t, "php.pool.cpu", ag.cmds[0])
	masters := ag.params[0]["masters"].([]map[string]any)
	assert.Equal(t, uint32(30), masters[0]["cpu_quota_percent"], "default = half of the effective 60")
}

// Fail closed: a limits lookup error means no CPU call and no master, never a
// master with no quota or 100%.
func TestApplyDedicatedForPoolFailsClosedOnLookupError(t *testing.T) {
	ag := &seqAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	deps := cpuDeps(ag, []models.Domain{dom}, 0, &overrideLookup{err: errors.New("db down")})

	err := phppoolops.ApplyDedicatedForPool(context.Background(), deps, dedPool(), nil)
	require.Error(t, err)
	assert.Empty(t, ag.cmds, "no cpu cap and no master when the quota is unknown")
}

// An explicit cap above a package cut is clamped to the quota (tighter), never
// left unlimited.
func TestApplyDedicatedForPoolClampsExplicitToQuota(t *testing.T) {
	ag := &seqAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	dom.PHPCPUQuotaPercent = u32p(90)
	deps := cpuDeps(ag, []models.Domain{dom}, 40, &overrideLookup{})

	require.NoError(t, phppoolops.ApplyDedicatedForPool(context.Background(), deps, dedPool(), nil))
	masters := ag.params[0]["masters"].([]map[string]any)
	assert.Equal(t, uint32(40), masters[0]["cpu_quota_percent"])
}

// A dedicated domain with no room gets no CPU call and no master, and the
// others of the pool still apply.
func TestApplyDedicatedForPoolSkipsNoRoom(t *testing.T) {
	ag := &seqAgent{}
	a := dedDomain(dedDomainA, "a.example.com", true)
	b := dedDomain("01BX5ZZKBKACTAV9WEVGEMMVRY", "b.example.com", true)
	deps := cpuDeps(ag, []models.Domain{a, b}, 0, &overrideLookup{})

	err := phppoolops.ApplyDedicatedForPool(context.Background(), deps, dedPool(), nil)
	require.NoError(t, err, "no room is a skip, not an error")
	assert.Equal(t, []string{"php.pool.cpu", "php.pool.apply"}, ag.cmds, "a's cpu + apply only")
	assert.Equal(t, "alice-s01arz3ndektsv4rrffq69g5fav", ag.params[1]["slug"])
}

// Only accepted sites are listed for the CPU sync (the same predicate as the
// pool split): B is rejected here and gets nothing.
func TestDedicatedCPUMastersListsAcceptedOnly(t *testing.T) {
	a := dedDomain(dedDomainA, "a.example.com", true)
	b := dedDomain("01BX5ZZKBKACTAV9WEVGEMMVRY", "b.example.com", true)
	pools := []models.PHPPool{dedPool()}
	masters, err := phppoolops.DedicatedCPUMasters("alice", 80, pools, []models.Domain{a, b}, 0)
	require.NoError(t, err)
	require.Len(t, masters, 1)
	assert.Equal(t, "alice-s01arz3ndektsv4rrffq69g5fav", masters[0]["slug"])
	assert.Equal(t, uint32(40), masters[0]["cpu_quota_percent"])
}

// The sync resolves caps the way the apply does: an explicit cap above the
// quota is clamped, and a zero quota (unlimited) gives the 100% default.
func TestDedicatedCPUMastersCaps(t *testing.T) {
	a := dedDomain(dedDomainA, "a.example.com", true)
	a.PHPCPUQuotaPercent = u32p(90)
	masters, err := phppoolops.DedicatedCPUMasters("alice", 50, []models.PHPPool{dedPool()}, []models.Domain{a}, 0)
	require.NoError(t, err)
	assert.Equal(t, uint32(50), masters[0]["cpu_quota_percent"])

	masters, err = phppoolops.DedicatedCPUMasters("alice", 0, []models.PHPPool{dedPool()}, []models.Domain{a}, 0)
	require.NoError(t, err)
	assert.Equal(t, uint32(90), masters[0]["cpu_quota_percent"], "explicit kept when the account has no quota")
}

// ctxAgent records, per call, whether its context was already done and whether
// it had a deadline. It never fails.
type ctxAgent struct {
	seqAgent
	errs      []error
	deadlines []bool
}

func (a *ctxAgent) Call(ctx context.Context, command string, params any) (json.RawMessage, error) {
	_, hasDeadline := ctx.Deadline()
	a.errs = append(a.errs, ctx.Err())
	a.deadlines = append(a.deadlines, hasDeadline)
	return a.seqAgent.Call(ctx, command, params)
}

// Finding E: a caller whose budget is spent (a slow pool apply) must not starve
// the dedicated masters' re-apply. The masters run on their own, bounded context.
func TestApplyDedicatedForPoolSurvivesACanceledCaller(t *testing.T) {
	dom := dedDomain(dedDomainA, "a.example.com", true)
	deps := cpuDeps(&seqAgent{}, []models.Domain{dom}, 100, &overrideLookup{})
	ag := &ctxAgent{}
	deps.Agent = ag
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the pool apply used up the caller's time

	require.NoError(t, phppoolops.ApplyDedicatedForPool(ctx, deps, dedPool(), nil))
	require.Equal(t, []string{"php.pool.cpu", "php.pool.apply"}, ag.seqAgent.cmds)
	for i := range ag.errs {
		assert.NoError(t, ag.errs[i], "call %d ran on the canceled caller context", i)
		assert.True(t, ag.deadlines[i], "call %d has no deadline of its own", i)
	}
}

// The budget grows with the masters: 15 s each, at most 2 min.
func TestDedicatedApplyBudget(t *testing.T) {
	cases := map[int]time.Duration{1: 15 * time.Second, 3: 45 * time.Second, 8: 2 * time.Minute, 50: 2 * time.Minute}
	for n, want := range cases {
		assert.Equal(t, want, phppoolops.DedicatedApplyBudget(n), "masters=%d", n)
	}
}
