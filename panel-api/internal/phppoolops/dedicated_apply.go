package phppoolops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ErrNoDedicatedRoom means AllocateWorkers gave the domain no master: its cap
// would push the account's process.max below DedicatedAccountFloor (GH #2680
// decision 2). The API answers 422 for it.
var ErrNoDedicatedRoom = errors.New("no room for a dedicated PHP master: the account keeps at least 4 workers")

// dedicatedSocketWait is how long ApplyDedicated waits for the new master's
// socket before it reports not ready (the caller then keeps the section).
const dedicatedSocketWait = 2 * time.Second

// DedicatedParams is the php.pool.apply payload of a dedicated master: the
// account's base params (the same hardening) with its own slug, ondemand, the
// site cap as pm.max_children and process.max, and no sites (GH #2680).
func DedicatedParams(base map[string]any, slug string, siteCap uint32) map[string]any {
	p := make(map[string]any, len(base)+6)
	for k, v := range base {
		p[k] = v
	}
	p["slug"] = slug
	p["additive"] = true
	p["pm_mode"] = "ondemand"
	p["pm_max_children"] = siteCap
	p["process_max"] = siteCap
	p["sites"] = []map[string]any{}
	return p
}

// ApplyDedicated starts a domain's dedicated master (GH #2680 phase 2), in the
// order the no-downtime switch needs: the CPU cap first, so the master never
// runs uncapped, then the pool. It does not touch the account pool or the
// vhost; the caller schedules the domain once ready is true. cpuPercent is the
// resolved cap (DedicatedCPUPercent). socketReady reports whether the master's
// socket is up; nil means ready at once.
func ApplyDedicated(ctx context.Context, deps ReconcileDeps, pool models.PHPPool, domain models.Domain, cpuPercent uint32, socketReady func(path string) bool) (bool, error) {
	base, username, isDefault, pkgSiteCap, err := poolApplyBase(ctx, deps, pool)
	if err != nil {
		return false, err
	}
	if deps.Domains == nil {
		return false, errors.New("dedicated PHP master: no domain lister wired")
	}
	domains, _, err := deps.Domains.ListByUserID(ctx, pool.UserID, repository.ListOptions{OmitHeavyColumns: true})
	if err != nil {
		return false, fmt.Errorf("list domains: %w", err)
	}
	// The same split PoolSitesAlloc gives the pool decides whether this domain fits.
	sites, _ := PoolSitesAlloc(pool, username, isDefault, domains, nil, pkgSiteCap)
	var siteCap uint32
	found := false
	for _, s := range sites {
		if s["id"] != domain.ID {
			continue
		}
		found = true
		if dedicated, _ := s["dedicated"].(bool); !dedicated {
			return false, ErrNoDedicatedRoom
		}
		siteCap = s["max_children"].(uint32)
	}
	if !found {
		return false, fmt.Errorf("domain %s is not bound to pool %s", domain.ID, pool.ID)
	}

	slug := models.DedicatedPoolSlug(username, pool.PHPVersion, isDefault, domain.ID)
	if models.DedicatedSocketPath(username, pool.PHPVersion, isDefault, domain.ID) == "" {
		return false, fmt.Errorf("dedicated socket path for %s is too long", domain.ID)
	}

	// The cap comes first: the master starts under it (systemd drop-in).
	cpuParams := map[string]any{
		"username": username,
		"masters":  []map[string]any{{"slug": slug, "cpu_quota_percent": cpuPercent}},
	}
	if _, err := deps.Agent.Call(ctx, "php.pool.cpu", cpuParams); err != nil {
		return false, fmt.Errorf("cpu cap: %w", err)
	}
	if _, err := deps.Agent.Call(ctx, "php.pool.apply", DedicatedParams(base, slug, siteCap)); err != nil {
		// The cap drop-in is already written and nothing lists it: remove the
		// half-made master. Its error is logged; the apply error is what counts.
		if _, rerr := deps.Agent.Call(ctx, "php.pool.remove", map[string]any{"username": username, "slug": slug}); rerr != nil {
			slog.ErrorContext(ctx, "phppoolops.ApplyDedicated: remove after failed apply", "error", rerr, "slug", slug)
		}
		return false, fmt.Errorf("dedicated master: %w", err)
	}
	if socketReady == nil {
		return true, nil
	}
	sock := models.DedicatedSocketPath(username, pool.PHPVersion, isDefault, domain.ID)
	deadline := time.Now().Add(dedicatedSocketWait)
	for {
		if socketReady(sock) {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
