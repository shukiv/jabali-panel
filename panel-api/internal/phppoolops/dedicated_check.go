package phppoolops

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/limits"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Rules of the admin dedicated-master endpoint and the `domain php-dedicated`
// CLI (GH #2680 step 7). Both call these, so the rules live once.

// Rejection codes: a 422 with error = Code.
const (
	DedicatedNoPHP     = "no_php"
	DedicatedWebOff    = "web_off"
	DedicatedProxy     = "proxy_domain"
	DedicatedDockerApp = "docker_app"
	DedicatedCPURange  = "cpu_out_of_range"
	DedicatedNoRoom    = "no_room"
)

// DedicatedRejected is a domain-rule refusal (422). Any other error from these
// functions is a lookup failure (500), never a refusal.
type DedicatedRejected struct {
	Code   string
	Detail string
}

func (e *DedicatedRejected) Error() string { return e.Code + ": " + e.Detail }

// DedicatedSplitResult is the pool split as it stands for one domain.
type DedicatedSplitResult struct {
	Username  string
	IsDefault bool
	// Accepted: the split gives the domain its own master.
	Accepted bool
	// WorkersLeft is the account master's budget after the dedicated sites
	// (AllocateWorkers' AccountProcessMax).
	WorkersLeft uint32
	// Dedicated maps every site the split gives a master to (domain ID -> name).
	Dedicated map[string]string
}

// DedicatedSplit runs the pool split over the owner's domains with dom's flag set
// to dedicated, the same split ApplyDedicated and the sections use.
func DedicatedSplit(ctx context.Context, deps ReconcileDeps, pool models.PHPPool, dom models.Domain, dedicated bool) (DedicatedSplitResult, error) {
	var res DedicatedSplitResult
	if deps.Domains == nil || deps.Users == nil || deps.Pools == nil {
		return res, errors.New("dedicated PHP master: domain, user or pool repository not wired")
	}
	_, username, isDefault, pkgSiteCap, err := poolApplyBase(ctx, deps, pool)
	if err != nil {
		return res, err
	}
	pools, err := deps.Pools.ListByUserID(ctx, pool.UserID)
	if err != nil {
		return res, fmt.Errorf("list pools: %w", err)
	}
	isDefault = len(pools) == 0 || pools[0].ID == pool.ID
	domains, _, err := deps.Domains.ListByUserID(ctx, pool.UserID, repository.ListOptions{OmitHeavyColumns: true})
	if err != nil {
		return res, fmt.Errorf("list domains: %w", err)
	}
	for i := range domains {
		if domains[i].ID == dom.ID {
			domains[i].PHPDedicated = dedicated
		}
	}
	sites, left := PoolSitesAlloc(pool, username, isDefault, domains, nil, pkgSiteCap)
	res = DedicatedSplitResult{Username: username, IsDefault: isDefault, WorkersLeft: left, Dedicated: map[string]string{}}
	for _, s := range sites {
		ded, _ := s["dedicated"].(bool)
		id, _ := s["id"].(string)
		if ded {
			res.Dedicated[id], _ = s["name"].(string)
		}
		if id == dom.ID {
			res.Accepted = ded
		}
	}
	return res, nil
}

// CheckDedicated applies the endpoint and CLI rules to setting dom's dedicated
// flag to enabled with CPU cap cpu (nil = default). A disable is always allowed
// (only a CPU value is checked). It returns *DedicatedRejected for a 422, or
// another error for a lookup failure (500).
func CheckDedicated(ctx context.Context, deps ReconcileDeps, dom models.Domain, enabled bool, cpu *uint32) (*DedicatedRejected, error) {
	if !enabled && cpu == nil {
		return nil, nil
	}
	if enabled {
		switch {
		case dom.PHPPoolID == nil || *dom.PHPPoolID == "":
			return &DedicatedRejected{Code: DedicatedNoPHP, Detail: "the domain has no PHP pool"}, nil
		case dom.WebDisabled:
			return &DedicatedRejected{Code: DedicatedWebOff, Detail: "web is off for this domain"}, nil
		case dom.ReverseProxyPort > 0:
			return &DedicatedRejected{Code: DedicatedProxy, Detail: "a reverse-proxy domain has no PHP master"}, nil
		case dom.ManagedBy == models.DomainManagedByDockerApp:
			return &DedicatedRejected{Code: DedicatedDockerApp, Detail: "a docker-app domain has no PHP master"}, nil
		}
	}
	eff, err := EffectiveCPUQuota(ctx, deps, dom.UserID)
	if err != nil {
		return nil, err
	}
	if _, err := DedicatedCPUPercent(eff, cpu); err != nil {
		return &DedicatedRejected{Code: DedicatedCPURange, Detail: err.Error()}, nil
	}
	if !enabled {
		return nil, nil
	}
	pool, err := deps.Pools.FindByID(ctx, *dom.PHPPoolID)
	if err != nil {
		return nil, fmt.Errorf("load pool: %w", err)
	}
	// Refuse when the new master would take the room of a site the pool already
	// gives one: the split serves domains in ID order, so a lower ID can push a
	// higher one back to a section. The sites accepted now are the baseline.
	before, err := DedicatedSplit(ctx, deps, *pool, dom, dom.PHPDedicated)
	if err != nil {
		return nil, err
	}
	after, err := DedicatedSplit(ctx, deps, *pool, dom, true)
	if err != nil {
		return nil, err
	}
	if !after.Accepted {
		return &DedicatedRejected{Code: DedicatedNoRoom, Detail: ErrNoDedicatedRoom.Error()}, nil
	}
	lost := make([]string, 0, len(before.Dedicated))
	for id := range before.Dedicated {
		if _, ok := after.Dedicated[id]; !ok && id != dom.ID {
			lost = append(lost, id)
		}
	}
	if len(lost) > 0 {
		sort.Strings(lost)
		name := before.Dedicated[lost[0]]
		return &DedicatedRejected{Code: DedicatedNoRoom, Detail: name + " would lose its dedicated PHP master: " + ErrNoDedicatedRoom.Error()}, nil
	}
	return nil, nil
}

// CPUMax is the admin's upper bound for a dedicated master's CPU cap: the
// account's effective quota, or limits.MaxCPUQuotaPercent when it has none.
func CPUMax(eff uint32) uint32 {
	if eff == 0 {
		return limits.MaxCPUQuotaPercent
	}
	return eff
}

// ApplyDedicatedCPU sends php.pool.cpu alone for dom's dedicated master: a
// cap-only change, with no pool apply and no reload (GH #2680 step 7).
func ApplyDedicatedCPU(ctx context.Context, deps ReconcileDeps, pool models.PHPPool, dom models.Domain) error {
	_, username, isDefault, _, err := poolApplyBase(ctx, deps, pool)
	if err != nil {
		return err
	}
	eff, err := EffectiveCPUQuota(ctx, deps, pool.UserID)
	if err != nil {
		return err
	}
	cpu, err := dedicatedCPU(eff, dom.PHPCPUQuotaPercent)
	if err != nil {
		return err
	}
	slug := models.DedicatedPoolSlug(username, pool.PHPVersion, isDefault, dom.ID)
	_, err = deps.Agent.Call(ctx, "php.pool.cpu", map[string]any{
		"username": username,
		"masters":  []map[string]any{{"slug": slug, "cpu_quota_percent": cpu}},
	})
	return err
}

// DedicatedView is what GET /admin/domains/:id/php-dedicated and
// `domain php-dedicated show` report for one domain.
type DedicatedView struct {
	Enabled            bool
	CPUQuotaPercent    *uint32
	CPUDefault, CPUMax uint32
	Accepted           bool
	WorkersLeft        uint32
	// SocketPath is the dedicated master's socket, "" unless the domain is enabled
	// and bound to a pool.
	SocketPath string
}

// DedicatedViewOf resolves the view of dom. A lookup error is returned, never
// read as "no quota" or "not accepted".
func DedicatedViewOf(ctx context.Context, deps ReconcileDeps, dom models.Domain) (DedicatedView, error) {
	v := DedicatedView{Enabled: dom.PHPDedicated, CPUQuotaPercent: dom.PHPCPUQuotaPercent}
	eff, err := EffectiveCPUQuota(ctx, deps, dom.UserID)
	if err != nil {
		return v, err
	}
	v.CPUDefault, _ = DedicatedCPUPercent(eff, nil)
	v.CPUMax = CPUMax(eff)
	if dom.PHPPoolID == nil || *dom.PHPPoolID == "" || deps.Pools == nil {
		return v, nil
	}
	pool, err := deps.Pools.FindByID(ctx, *dom.PHPPoolID)
	if errors.Is(err, repository.ErrNotFound) {
		return v, nil
	}
	if err != nil {
		return v, fmt.Errorf("load pool: %w", err)
	}
	split, err := DedicatedSplit(ctx, deps, *pool, dom, dom.PHPDedicated)
	if err != nil {
		return v, err
	}
	v.Accepted, v.WorkersLeft = split.Accepted, split.WorkersLeft
	if dom.PHPDedicated {
		v.SocketPath = models.DedicatedSocketPath(split.Username, pool.PHPVersion, split.IsDefault, dom.ID)
	}
	return v, nil
}
