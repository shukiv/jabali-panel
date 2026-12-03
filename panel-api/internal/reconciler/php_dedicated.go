package reconciler

import (
	"context"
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
