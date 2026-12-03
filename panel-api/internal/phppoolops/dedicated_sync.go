package phppoolops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/limits"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// EffectiveCPUQuota is the account's CPU quota as jabali-user-<u>.slice
// enforces it: the package's value with the per-user override on top, resolved
// by limits.Resolve (the same resolver ReconcileUserLimits applies). 0 means no
// quota. A lookup error is returned: it is never read as "no quota".
func EffectiveCPUQuota(ctx context.Context, deps ReconcileDeps, userID string) (uint32, error) {
	if deps.Users == nil || deps.Packages == nil || deps.LimitOverrides == nil {
		return 0, errors.New("dedicated PHP master: limit resolvers not wired")
	}
	user, err := deps.Users.FindByID(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("load user: %w", err)
	}
	var pkgL *limits.PackageLimits
	if user.PackageID != nil && *user.PackageID != "" {
		pkg, perr := deps.Packages.FindByID(ctx, *user.PackageID)
		switch {
		case perr == nil && pkg != nil:
			pkgL = &limits.PackageLimits{CPUQuotaPercent: pkg.CPUQuotaPercent}
		case perr != nil && !errors.Is(perr, repository.ErrNotFound):
			return 0, fmt.Errorf("load package: %w", perr)
		}
	}
	var ovL *limits.OverrideLimits
	o, oerr := deps.LimitOverrides.FindByUserID(ctx, userID)
	switch {
	case oerr == nil && o != nil:
		ovL = &limits.OverrideLimits{CPUQuotaPercent: o.CPUQuotaPercent}
	case oerr != nil && !errors.Is(oerr, repository.ErrNotFound):
		return 0, fmt.Errorf("load limit override: %w", oerr)
	}
	return limits.Resolve(pkgL, ovL).CPUQuotaPercent, nil
}

// dedicatedCPU is a domain's cap: DedicatedCPUPercent, except that an explicit
// value above a quota the package was cut to is clamped to that quota. The
// clamp is tighter, never unlimited.
func dedicatedCPU(eff uint32, explicit *uint32) (uint32, error) {
	v, err := DedicatedCPUPercent(eff, explicit)
	if err != nil && eff > 0 && explicit != nil && *explicit > eff {
		return eff, nil
	}
	return v, err
}

// AcceptedDedicated maps each domain of pool that gets a dedicated master (the
// pool split accepts it, decision 2) to that master's slug. Every other site
// stays a section. keep is the same predicate the pool apply uses.
func AcceptedDedicated(pool models.PHPPool, username string, isDefault bool, domains []models.Domain, keep func(string) bool, pkgSiteCap uint32) map[string]string {
	out := map[string]string{}
	sites, _ := PoolSitesAlloc(pool, username, isDefault, domains, keep, pkgSiteCap)
	for _, s := range sites {
		if ded, _ := s["dedicated"].(bool); !ded {
			continue
		}
		id, _ := s["id"].(string)
		out[id] = models.DedicatedPoolSlug(username, pool.PHPVersion, isDefault, id)
	}
	return out
}

// DedicatedCPUMasters lists the php.pool.cpu entries of a user's accepted
// dedicated masters, with each cap resolved from eff (the effective quota).
// pools are in ListByUserID order: pools[0] is the default. pkgSiteCap is the
// package's per-site cap. An error means the caller sends nothing.
func DedicatedCPUMasters(username string, eff uint32, pools []models.PHPPool, domains []models.Domain, pkgSiteCap uint32) ([]map[string]any, error) {
	byID := make(map[string]models.Domain, len(domains))
	for _, d := range domains {
		byID[d.ID] = d
	}
	masters := []map[string]any{}
	for j := range pools {
		isDefault := j == 0
		for id, slug := range AcceptedDedicated(pools[j], username, isDefault, domains, nil, pkgSiteCap) {
			cpu, err := dedicatedCPU(eff, byID[id].PHPCPUQuotaPercent)
			if err != nil {
				return nil, err
			}
			masters = append(masters, map[string]any{"slug": slug, "cpu_quota_percent": cpu})
		}
	}
	return masters, nil
}

// ApplyDedicatedDomain starts or re-applies one domain's dedicated master with
// its resolved CPU cap (decision 1). ready is ApplyDedicated's answer.
func ApplyDedicatedDomain(ctx context.Context, deps ReconcileDeps, pool models.PHPPool, domain models.Domain, socketReady func(string) bool) (bool, error) {
	eff, err := EffectiveCPUQuota(ctx, deps, pool.UserID)
	if err != nil {
		return false, err
	}
	cpu, err := dedicatedCPU(eff, domain.PHPCPUQuotaPercent)
	if err != nil {
		return false, err
	}
	return ApplyDedicated(ctx, deps, pool, domain, cpu, socketReady)
}

// DedicatedApplyBudget is the time the dedicated re-apply of n masters gets:
// 15 s each, at most 2 min. It is separate from the caller's budget.
func DedicatedApplyBudget(n int) time.Duration {
	d := time.Duration(n) * 15 * time.Second
	if d > 2*time.Minute {
		return 2 * time.Minute
	}
	return d
}

// ApplyDedicatedForPool re-applies the dedicated masters of pool's web-on
// domains, so ini overrides, disable_functions and version changes reach them.
// A domain with no room is skipped; other failures are joined and returned.
// Callers run it after a successful pool apply and log the error only. The
// masters run under their own DedicatedApplyBudget, detached from ctx: a slow
// pool apply that used up the caller's time must not starve them.
func ApplyDedicatedForPool(ctx context.Context, deps ReconcileDeps, pool models.PHPPool, socketReady func(string) bool) error {
	if deps.Domains == nil {
		return nil
	}
	domains, _, err := deps.Domains.ListByUserID(ctx, pool.UserID, repository.ListOptions{OmitHeavyColumns: true})
	if err != nil {
		return fmt.Errorf("list domains: %w", err)
	}
	var masters []models.Domain
	for _, d := range domains {
		if d.PHPDedicated && !d.WebDisabled && d.PHPPoolID != nil && *d.PHPPoolID == pool.ID {
			masters = append(masters, d)
		}
	}
	if len(masters) == 0 {
		return nil
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DedicatedApplyBudget(len(masters)))
	defer cancel()
	var errs []error
	for _, d := range masters {
		if _, aerr := ApplyDedicatedDomain(actx, deps, pool, d, socketReady); aerr != nil && !errors.Is(aerr, ErrNoDedicatedRoom) {
			errs = append(errs, fmt.Errorf("domain %s: %w", d.ID, aerr))
		}
	}
	return errors.Join(errs...)
}
