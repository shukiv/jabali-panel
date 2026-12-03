package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Dedicated per-site PHP masters (GH #2680 phase 2): the reconciler's side.
// The pool split and the masters' apply live in phppoolops; this file decides
// when a master is started, kept, drained and removed.

// dedicatedApplyBackoff is the least time between two tries to start the same
// dedicated master from the sweep, so a socket that never comes up does not
// reload the account every tick.
const dedicatedApplyBackoff = 5 * time.Minute

// dedicatedDrain is how long an unwanted master keeps running before it is
// removed: the request timeout of its pool (330 s) plus 30 s, as for a
// versioned pool. Nginx's reload returns before old requests finish.
const dedicatedDrain = 360 * time.Second

// pkgSiteCap is the package's per-site worker cap, the input of the pool split.
// No package (or a deleted one) gives 0, the default. A lookup error is returned.
func (r *Reconciler) pkgSiteCap(ctx context.Context, user *models.User) (uint32, error) {
	if r.packages == nil || user.PackageID == nil || *user.PackageID == "" {
		return 0, nil
	}
	pkg, err := r.packages.FindByID(ctx, *user.PackageID)
	if errors.Is(err, repository.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return pkg.FpmSiteMaxChildren, nil
}

// acceptedDedicated maps the domains of pool that the pool split gives a
// dedicated master to (domain ID -> slug), over the user's current domains.
func (r *Reconciler) acceptedDedicated(ctx context.Context, user *models.User, pool *models.PHPPool, isDefault bool) (map[string]string, error) {
	domains, _, err := r.domains.ListByUserID(ctx, user.ID, repository.ListOptions{OmitHeavyColumns: true})
	if err != nil {
		return nil, err
	}
	pkgCap, err := r.pkgSiteCap(ctx, user)
	if err != nil {
		return nil, err
	}
	return phppoolops.AcceptedDedicated(*pool, *user.Username, isDefault, domains, r.poolKeepFn(pool.ID), pkgCap), nil
}

// sentSocket is the socket a domain.create sent: the site socket when one was
// sent, else the account's.
func sentSocket(siteSocket, accountSocket string) string {
	if siteSocket != "" {
		return siteSocket
	}
	return accountSocket
}

// vhostSocketIs reports whether the domain's last successful vhost write used
// socket. An unknown domain (not written since start) is false.
func (r *Reconciler) vhostSocketIs(domainID, socket string) bool {
	v, ok := r.vhostSocket.Load(domainID)
	return ok && v == socket
}

// dedicatedDeps is the phppoolops view of the reconciler's repositories.
func (r *Reconciler) dedicatedDeps() phppoolops.ReconcileDeps {
	return phppoolops.ReconcileDeps{
		Agent:          r.agent,
		Users:          r.users,
		Overrides:      r.phpPoolIniOverrides,
		Pools:          r.phpPools,
		Packages:       r.packages,
		Domains:        r.domains,
		LimitOverrides: r.limitOverrides,
	}
}

// applyDedicatedForPool re-applies a pool's dedicated masters after the pool
// was applied. Failures are logged only: the pool itself stays active, and the
// next tick retries.
func (r *Reconciler) applyDedicatedForPool(ctx context.Context, pool *models.PHPPool) {
	if r.phpPoolIniOverrides == nil || r.limitOverrides == nil {
		return
	}
	socketUp := func(p string) bool { return r.socketReady(ctx, p, 0, 0) }
	if err := phppoolops.ApplyDedicatedForPool(ctx, r.dedicatedDeps(), *pool, socketUp); err != nil {
		r.log.Warn("dedicated PHP masters: apply failed; retried next tick", "pool_id", pool.ID, "err", err)
	}
}

// dedicatedDomainID is the domain ID a dedicated slug (`<pool slug>-s<ULID>`)
// belongs to. ok is false for any other slug.
func dedicatedDomainID(slug string) (string, bool) {
	i := strings.LastIndex(slug, "-s")
	if i < 0 || len(slug)-i-2 != 26 {
		return "", false
	}
	return strings.ToUpper(slug[i+2:]), true
}

// dedicatedLive reports whether a domain's dedicated master is wanted: flagged,
// web-on and bound to a pool. Whether the split accepts it is decided per pool.
func dedicatedLive(d models.Domain) bool {
	return d.PHPDedicated && !d.WebDisabled && d.PHPPoolID != nil
}

// reconcileDedicatedFPM starts the accepted dedicated masters whose socket is
// missing (a new flag, a pool re-created, a master that died). A start is
// tried at most once per dedicatedApplyBackoff per domain. The domain loop
// then moves the vhost to the master, once it is up.
func (r *Reconciler) reconcileDedicatedFPM(ctx context.Context) {
	if r.phpPools == nil || r.users == nil || r.domains == nil || r.agent == nil {
		return
	}
	if r.phpPoolIniOverrides == nil || r.limitOverrides == nil {
		return
	}
	users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("reconcile dedicated PHP masters: list users failed", "err", err)
		return
	}
	byUser := r.domainsByUser(ctx)
	deps := r.dedicatedDeps()
	socketUp := func(p string) bool { return r.socketReady(ctx, p, 0, 0) }
	// running is the agent's view of the masters, fetched once and only when a
	// socket is up: a socket file outlives a master systemd gave up on.
	var running map[string]bool
	for i := range users {
		u := &users[i]
		if u.Username == nil || *u.Username == "" || u.IsAdmin {
			continue
		}
		domains := byUser[u.ID]
		if !hasDedicatedFlag(domains) {
			continue
		}
		pools, err := r.phpPools.ListByUserID(ctx, u.ID)
		if err != nil {
			r.log.Warn("reconcile dedicated PHP masters: list pools failed", "user_id", u.ID, "err", err)
			continue
		}
		pkgCap, err := r.pkgSiteCap(ctx, u)
		if err != nil {
			r.log.Warn("reconcile dedicated PHP masters: package lookup failed", "user_id", u.ID, "err", err)
			continue
		}
		byID := make(map[string]models.Domain, len(domains))
		for _, d := range domains {
			byID[d.ID] = d
		}
		for j := range pools {
			pool := &pools[j]
			if pool.Status != "active" && pool.Status != "ready" {
				continue
			}
			for id := range phppoolops.AcceptedDedicated(*pool, *u.Username, j == 0, domains, r.poolKeepFn(pool.ID), pkgCap) {
				sock := models.DedicatedSocketPath(*u.Username, pool.PHPVersion, j == 0, id)
				if sock == "" {
					continue
				}
				if socketUp(sock) {
					if running == nil {
						if running, err = r.dedicatedRunning(ctx); err != nil {
							r.log.Warn("reconcile dedicated PHP masters: list failed; nothing started this tick", "err", err)
							return
						}
					}
					// A master not listed as running (or not listed at all) is re-applied.
					if running[models.DedicatedPoolSlug(*u.Username, pool.PHPVersion, j == 0, id)] {
						continue
					}
				}
				if last, ok := r.dedicatedApplyAt.Load(id); ok && time.Since(last.(time.Time)) < dedicatedApplyBackoff {
					continue
				}
				r.dedicatedApplyAt.Store(id, time.Now())
				ready, aerr := phppoolops.ApplyDedicatedDomain(ctx, deps, *pool, byID[id], socketUp)
				if aerr != nil {
					r.log.Warn("reconcile dedicated PHP masters: start failed; retried after backoff", "domain_id", id, "err", aerr)
					continue
				}
				r.log.Info("dedicated PHP master started", "domain_id", id, "username", *u.Username, "ready", ready)
			}
		}
	}
}

// dedicatedRunning maps each dedicated master the agent lists to whether its unit
// is running (php.pool.dedicated.list).
func (r *Reconciler) dedicatedRunning(ctx context.Context) (map[string]bool, error) {
	raw, err := r.agent.Call(ctx, "php.pool.dedicated.list", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Masters []struct {
			Slug   string `json:"slug"`
			Active bool   `json:"active"`
		} `json:"masters"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(resp.Masters))
	for _, m := range resp.Masters {
		out[m.Slug] = m.Active
	}
	return out, nil
}

func hasDedicatedFlag(domains []models.Domain) bool {
	for _, d := range domains {
		if d.PHPDedicated {
			return true
		}
	}
	return false
}

// revertRejectedDedicated re-renders a flagged domain the pool split no longer
// accepts (no room after the account cap was lowered) while its vhost still uses
// its dedicated socket. The re-render moves the vhost back to the section; the
// reaper then drains and removes the master. A domain is re-queued at most once
// per dedicatedApplyBackoff.
func (r *Reconciler) revertRejectedDedicated(ctx context.Context) {
	if r.phpPools == nil || r.users == nil || r.domains == nil {
		return
	}
	users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("revert rejected dedicated PHP masters: list users failed", "err", err)
		return
	}
	byUser := r.domainsByUser(ctx)
	for i := range users {
		u := &users[i]
		if u.Username == nil || *u.Username == "" || u.IsAdmin {
			continue
		}
		domains := byUser[u.ID]
		if !hasDedicatedFlag(domains) {
			continue
		}
		pools, err := r.phpPools.ListByUserID(ctx, u.ID)
		if err != nil {
			r.log.Warn("revert rejected dedicated PHP masters: list pools failed", "user_id", u.ID, "err", err)
			continue
		}
		pkgCap, err := r.pkgSiteCap(ctx, u)
		if err != nil {
			r.log.Warn("revert rejected dedicated PHP masters: package lookup failed", "user_id", u.ID, "err", err)
			continue
		}
		for j := range pools {
			pool := &pools[j]
			isDefault := j == 0
			accepted := phppoolops.AcceptedDedicated(*pool, *u.Username, isDefault, domains, r.poolKeepFn(pool.ID), pkgCap)
			for _, d := range domains {
				if !dedicatedLive(d) || *d.PHPPoolID != pool.ID {
					continue
				}
				if _, ok := accepted[d.ID]; ok {
					continue
				}
				if !r.vhostSocketIs(d.ID, models.DedicatedSocketPath(*u.Username, pool.PHPVersion, isDefault, d.ID)) {
					continue
				}
				if last, ok := r.dedicatedRevertAt.Load(d.ID); ok && time.Since(last.(time.Time)) < dedicatedApplyBackoff {
					continue
				}
				r.dedicatedRevertAt.Store(d.ID, time.Now())
				r.log.Info("dedicated PHP master no longer accepted; vhost re-rendered to its section", "domain_id", d.ID, "username", *u.Username)
				r.Schedule(d.ID)
			}
		}
	}
}

// dedicatedSlugSocket is the socket of a master with this slug.
func dedicatedSlugSocket(slug string) string {
	return "/run/php/jabali-" + slug + "/fpm.sock"
}

// reapDedicatedFPM removes the dedicated masters nothing wants any more
// (GH #2680 decision 6 / plan 3). A master is kept while its slug is accepted
// for a user, or while a live domain's vhost still uses it (or its socket is
// not known after a restart). Otherwise it is drained for dedicatedDrain and
// then removed. Any failed lookup removes nothing this pass, and so does a
// domain list that was cut at the page limit. A master whose owner is not a
// known user is never removed.
func (r *Reconciler) reapDedicatedFPM(ctx context.Context, allDomains []models.Domain, total int64) {
	if r.phpPools == nil || r.users == nil || r.agent == nil || r.domains == nil {
		return
	}
	if int64(len(allDomains)) < total {
		return
	}
	users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("reap dedicated PHP masters: list users failed", "err", err)
		return
	}
	byUser := make(map[string][]models.Domain)
	domainByID := make(map[string]models.Domain, len(allDomains))
	for _, d := range allDomains {
		byUser[d.UserID] = append(byUser[d.UserID], d)
		domainByID[d.ID] = d
	}
	known := make(map[string]*models.User, len(users))
	wanted := map[string]bool{}
	for i := range users {
		u := &users[i]
		if u.Username == nil || *u.Username == "" || u.IsAdmin {
			continue
		}
		known[*u.Username] = u
		domains := byUser[u.ID]
		if !hasDedicatedFlag(domains) {
			continue
		}
		pools, perr := r.phpPools.ListByUserID(ctx, u.ID)
		if perr != nil {
			r.log.Warn("reap dedicated PHP masters: list pools failed; nothing removed", "user_id", u.ID, "err", perr)
			return
		}
		pkgCap, cerr := r.pkgSiteCap(ctx, u)
		if cerr != nil {
			r.log.Warn("reap dedicated PHP masters: package lookup failed; nothing removed", "user_id", u.ID, "err", cerr)
			return
		}
		for j := range pools {
			for _, slug := range phppoolops.AcceptedDedicated(pools[j], *u.Username, j == 0, domains, r.poolKeepFn(pools[j].ID), pkgCap) {
				wanted[slug] = true
			}
		}
	}

	raw, err := r.agent.Call(ctx, "php.pool.dedicated.list", nil)
	if err != nil {
		r.log.Warn("reap dedicated PHP masters: list failed; nothing removed", "err", err)
		return
	}
	var resp struct {
		Masters []struct {
			Slug     string `json:"slug"`
			Username string `json:"username"`
		} `json:"masters"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		r.log.Warn("reap dedicated PHP masters: bad list response; nothing removed", "err", err)
		return
	}

	r.dedicatedMu.Lock()
	prev := r.dedicatedReleasable
	r.dedicatedMu.Unlock()
	next := map[string]time.Time{}
	now := time.Now()
	for _, m := range resp.Masters {
		owner, ok := known[m.Username]
		if !ok {
			continue // never remove a master whose owner is not a known user
		}
		if wanted[m.Slug] {
			continue
		}
		if id, ok := dedicatedDomainID(m.Slug); ok {
			// A live domain's vhost decides: keep while it uses the master, or
			// while the socket is not known (after a restart).
			if d, live := domainByID[id]; live && !d.WebDisabled && d.UserID == owner.ID {
				if vs, seen := r.vhostSocket.Load(id); !seen || vs == dedicatedSlugSocket(m.Slug) {
					continue
				}
			}
		}
		since, seen := prev[m.Slug]
		if !seen {
			since = now
		}
		next[m.Slug] = since
		if now.Sub(since) < dedicatedDrain {
			continue
		}
		if err := r.removeDedicatedMaster(ctx, m.Username, m.Slug); err != nil {
			r.log.Warn("reap dedicated PHP masters: remove failed; retried next pass", "slug", m.Slug, "err", err)
			continue
		}
		delete(next, m.Slug)
		r.log.Info("reaped dedicated PHP master", "slug", m.Slug)
	}
	r.dedicatedMu.Lock()
	r.dedicatedReleasable = next
	r.dedicatedMu.Unlock()
}

// removeDedicatedMaster stops and removes one dedicated master (php.pool.remove).
func (r *Reconciler) removeDedicatedMaster(ctx context.Context, username, slug string) error {
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := r.agent.Call(callCtx, "php.pool.remove", map[string]any{"username": username, "slug": slug})
	return err
}

// syncDedicatedCPU sends php.pool.cpu for the user's accepted dedicated masters,
// with each cap resolved from eff, the account's effective quota. It never
// reloads FPM: the cap is a drop-in plus a live set-property agent-side.
func (r *Reconciler) syncDedicatedCPU(ctx context.Context, u *models.User, eff uint32, domains []models.Domain) {
	pools, err := r.phpPools.ListByUserID(ctx, u.ID)
	if err != nil {
		r.log.Warn("dedicated PHP master CPU sync: list pools failed", "user_id", u.ID, "err", err)
		return
	}
	pkgCap, err := r.pkgSiteCap(ctx, u)
	if err != nil {
		r.log.Warn("dedicated PHP master CPU sync: package lookup failed", "user_id", u.ID, "err", err)
		return
	}
	masters, err := phppoolops.DedicatedCPUMasters(*u.Username, eff, pools, domains, pkgCap)
	if err != nil {
		r.log.Warn("dedicated PHP master CPU sync: cap unresolved", "user_id", u.ID, "err", err)
		return
	}
	if len(masters) == 0 {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := r.agent.Call(callCtx, "php.pool.cpu", map[string]any{"username": *u.Username, "masters": masters}); err != nil {
		r.log.Warn("dedicated PHP master CPU sync: agent call failed", "user_id", u.ID, "err", err)
	}
}
