// JAB-243 — DB storage quota enforcement (the enforceable subset).
//
// Tenant database files live under /var/lib/mysql, outside every POSIX
// quota, so package disk limits never bounded them. A true hard cap
// needs per-tenant tablespaces / project-quota filesystems (tracked on
// the ticket); what IS enforceable today is the classic hosting
// pattern: when a tenant's summed DB footprint reaches the package disk
// quota, revoke the WRITE privileges on their database users — SELECT,
// DELETE and DROP stay, so the tenant can read and free space — and
// restore the owner-intended grants once usage drops below 90%
// (hysteresis: a tenant sitting exactly at quota must not flap grants
// every sweep).
//
// Desired-state reconciliation, grants are the state (per-tick
// idempotency rule): every sweep computes over/under from live sizes
// and applies the matching grant set. The restore path re-applies the
// grant ROW's stored level — a deliberately read-only db user is never
// promoted to rw by the quota loop (intersection of owner intent and
// quota permission).
//
// MariaDB only: PostgreSQL's grant model has no privilege-list revoke
// that keeps SELECT (db.postgres.revoke is all-or-nothing) — a pg
// write-freeze is part of the hard-cap follow-up on the ticket. pg
// database sizes are likewise excluded from the enforcement sum so an
// over-quota pg footprint cannot freeze a tenant's mariadb writes the
// tenant can't fix by deleting mariadb rows.
//
// The in-memory edge map only dedupes notifications; a panel restart
// re-detects the edge and re-applies idempotent grants (harmless) with
// at most one repeat notification per over-quota tenant.
package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	dbQuotaEnforceInterval = time.Hour
	// dbQuotaEnforceRetry is how long to wait after a failed measure.
	dbQuotaEnforceRetry   = 5 * time.Minute
	dbQuotaRestorePercent = 90.0
)

// dbQuotaWriteRevoke is the privilege set removed at quota. SELECT,
// DELETE and DROP deliberately survive — the tenant must be able to
// read their data and free space to get back under.
var dbQuotaWriteRevoke = []string{"INSERT", "UPDATE", "CREATE", "ALTER", "INDEX"}

// WithDBQuotaEnforce wires the JAB-243 DB-quota sweep. Databases repo
// required; nil disables the loop. The freeze/restore mechanism lives
// agent-side (db.writes.set, snapshot-and-replay) so the reconciler
// needs only the tenant's database list — not grant/db-user rows, which
// CLI- and migration-created grants never populate.
func (r *Reconciler) WithDBQuotaEnforce(dbs repository.DatabaseRepository) *Reconciler {
	r.databases = dbs
	return r
}

// dbQuotaRetrySoon moves the run stamp back so a pass whose measure failed
// runs again after dbQuotaEnforceRetry instead of a full interval.
func (r *Reconciler) dbQuotaRetrySoon() {
	r.dbQuotaEnforceMu.Lock()
	r.dbQuotaEnforceLastRun = time.Now().Add(dbQuotaEnforceRetry - dbQuotaEnforceInterval)
	r.dbQuotaEnforceMu.Unlock()
}

// WithDBQuotaGrants wires the panel grant rows the restore sends the agent as
// the owner's intent (db.writes.set freeze=false, "grants"). Without them a
// frozen database is not restored: the agent would have nothing to grant.
func (r *Reconciler) WithDBQuotaGrants(grants repository.DatabaseUserGrantRepository, users repository.DatabaseUserRepository) *Reconciler {
	r.dbQuotaGrants = grants
	r.dbQuotaUsers = users
	return r
}

// dbQuotaGrantIntent is one panel grant row of a database, as db.writes.set
// reads it on restore.
type dbQuotaGrantIntent struct {
	DBUserName string `json:"db_user_name"`
	GrantLevel string `json:"grant_level"`
	Privileges string `json:"privileges"`
}

// dbQuotaGrantIntents lists the panel's grants on one mariadb database. The
// slice is never nil: an empty database sends "grants":[] (nobody gets
// writes back), which the agent tells apart from a missing field.
func (r *Reconciler) dbQuotaGrantIntents(ctx context.Context, dbID string) ([]dbQuotaGrantIntent, error) {
	if r.dbQuotaGrants == nil || r.dbQuotaUsers == nil {
		return nil, errors.New("grant repositories not wired")
	}
	rows, err := r.dbQuotaGrants.ListByDatabaseID(ctx, dbID)
	if err != nil {
		return nil, err
	}
	out := make([]dbQuotaGrantIntent, 0, len(rows))
	for _, g := range rows {
		u, uerr := r.dbQuotaUsers.FindByID(ctx, g.DatabaseUserID)
		if errors.Is(uerr, repository.ErrNotFound) {
			continue
		}
		if uerr != nil {
			return nil, uerr
		}
		if u == nil || (u.Engine != "" && u.Engine != "mariadb") {
			continue
		}
		out = append(out, dbQuotaGrantIntent{DBUserName: u.Username, GrantLevel: g.GrantLevel, Privileges: g.Privileges})
	}
	return out, nil
}

// reconcileDBQuotaEnforce is the hourly sweep. Cheap noop when disabled.
func (r *Reconciler) reconcileDBQuotaEnforce(ctx context.Context) {
	if r.databases == nil || r.users == nil || r.packages == nil || r.agent == nil {
		return
	}
	r.dbQuotaEnforceMu.Lock()
	if !r.dbQuotaEnforceLastRun.IsZero() && time.Since(r.dbQuotaEnforceLastRun) < dbQuotaEnforceInterval {
		r.dbQuotaEnforceMu.Unlock()
		return
	}
	r.dbQuotaEnforceLastRun = time.Now()
	r.dbQuotaEnforceMu.Unlock()

	// One agent call lists both schema sizes and persistent freeze snapshots;
	// uncapped users can then restore only databases that were actually frozen.
	raw, err := r.agent.Call(ctx, "db.usage.by_schema", map[string]any{})
	if err != nil {
		r.log.Warn("db_quota_enforce: usage query failed", "err", err)
		r.dbQuotaRetrySoon()
		return
	}
	var usage struct {
		Schemas []struct {
			Schema string `json:"schema"`
			Bytes  int64  `json:"bytes"`
		} `json:"schemas"`
	}
	if err := json.Unmarshal(raw, &usage); err != nil {
		r.log.Warn("db_quota_enforce: usage decode failed", "err", err)
		r.dbQuotaRetrySoon()
		return
	}
	bySchema := make(map[string]int64, len(usage.Schemas))
	for _, s := range usage.Schemas {
		bySchema[s.Schema] = s.Bytes
	}

	frozenSchemas := make(map[string]struct{})
	frozenRaw, ferr := r.agent.Call(ctx, "db.writes.frozen", map[string]any{})
	if ferr != nil {
		r.log.Warn("db_quota_enforce: frozen schema query failed", "err", ferr)
	} else {
		var frozen struct {
			Schemas []string `json:"schemas"`
		}
		if err := json.Unmarshal(frozenRaw, &frozen); err != nil {
			r.log.Warn("db_quota_enforce: frozen schema decode failed", "err", err)
		} else {
			for _, schema := range frozen.Schemas {
				frozenSchemas[schema] = struct{}{}
			}
		}
	}

	users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("db_quota_enforce: list users failed", "err", err)
		r.dbQuotaRetrySoon()
		return
	}
	type packageResult struct {
		pkg      *models.HostingPackage
		uncapped bool
		invalid  bool
	}
	pkgByID := make(map[string]packageResult)

	for i := range users {
		u := &users[i]
		if u.IsAdmin {
			continue
		}
		var pkg *models.HostingPackage
		uncapped := u.PackageID == nil || *u.PackageID == ""
		if !uncapped {
			result, ok := pkgByID[*u.PackageID]
			if !ok {
				p, perr := r.packages.FindByID(ctx, *u.PackageID)
				if perr != nil {
					if errors.Is(perr, repository.ErrNotFound) {
						uncapped = true
						pkgByID[*u.PackageID] = packageResult{uncapped: true}
					} else {
						pkgByID[*u.PackageID] = packageResult{invalid: true}
						continue
					}
				} else if p == nil {
					pkgByID[*u.PackageID] = packageResult{invalid: true}
					continue
				} else {
					pkgByID[*u.PackageID] = packageResult{pkg: p}
					pkg = p
				}
			} else if result.invalid {
				continue
			} else if result.uncapped {
				uncapped = true
			} else {
				pkg = result.pkg
			}
		}
		dbs, _, derr := r.databases.ListByUserID(ctx, u.ID, repository.ListOptions{Limit: 1000})
		if derr != nil || len(dbs) == 0 {
			continue
		}
		if uncapped || pkg.DiskQuotaMB <= 0 {
			var frozenDBs []models.Database
			for _, d := range dbs {
				if d.Engine != "" && d.Engine != "mariadb" {
					continue
				}
				if _, frozen := frozenSchemas[d.Name]; frozen {
					frozenDBs = append(frozenDBs, d)
				}
			}
			if len(frozenDBs) > 0 {
				var total int64
				for _, d := range frozenDBs {
					total += bySchema[d.Name]
				}
				r.applyDBQuotaState(ctx, u.ID, frozenDBs, true, total, 0, frozenSchemas)
			}
			continue
		}
		var total int64
		var mariaDBs []models.Database
		for _, d := range dbs {
			if d.Engine != "" && d.Engine != "mariadb" {
				continue
			}
			mariaDBs = append(mariaDBs, d)
			total += bySchema[d.Name]
		}
		if len(mariaDBs) == 0 {
			continue
		}
		quotaBytes := int64(pkg.DiskQuotaMB) * 1024 * 1024
		pct := float64(total) / float64(quotaBytes) * 100.0

		switch {
		case pct >= 100.0:
			r.applyDBQuotaState(ctx, u.ID, mariaDBs, false, total, quotaBytes, frozenSchemas)
		case pct < dbQuotaRestorePercent:
			r.applyDBQuotaState(ctx, u.ID, mariaDBs, true, total, quotaBytes, frozenSchemas)
			// 90–100%: hold whatever state the tenant is in.
		}
	}
}

// applyDBQuotaState freezes or restores writes on every mariadb database
// the tenant owns via the agent's db.writes.set (snapshot-and-replay).
// writable=false freezes (revoke the write set, note the grantees);
// writable=true restores from the live grants: for a frozen database the
// panel's grant rows ride along as the owner's intent, and the agent gives
// each live grantee back what its row allows. Idempotent: the agent no-ops
// a restore with no freeze marker.
func (r *Reconciler) applyDBQuotaState(ctx context.Context, userID string, dbs []models.Database, writable bool, total, quotaBytes int64, frozen map[string]struct{}) {
	// The agent's per-database freeze snapshot is the persistent source of
	// truth, so this drives entirely off the agent's `changed` reply — no
	// in-memory edge state to lose across a panel restart. Freeze and
	// restore are both idempotent agent-side (a second freeze re-asserts
	// without re-snapshotting; a restore with no snapshot is a no-op), so
	// calling every sweep is safe; `changed=true` marks the real
	// transition and is the only thing that notifies.
	anyChanged := false
	for _, d := range dbs {
		params := map[string]any{
			"db_name": d.Name,
			"freeze":  !writable,
		}
		if _, isFrozen := frozen[d.Name]; writable && isFrozen {
			// The agent restores from the live grants, using these rows as
			// the owner's intent; it never replays saved GRANT text.
			intents, ierr := r.dbQuotaGrantIntents(ctx, d.ID)
			if ierr != nil {
				r.log.Warn("db_quota_enforce: grant rows unavailable, restore skipped", "db", d.Name, "err", ierr)
				continue
			}
			params["grants"] = intents
		}
		raw, aerr := r.agent.Call(ctx, "db.writes.set", params)
		if aerr != nil {
			r.log.Warn("db_quota_enforce: writes.set failed", "db", d.Name, "freeze", !writable, "err", aerr)
			continue
		}
		var resp struct {
			Changed bool `json:"changed"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Changed {
			anyChanged = true
		}
	}
	if !anyChanged {
		return // already in the desired state — no transition, no notification
	}
	if writable {
		r.log.Info("db_quota_enforce: writes restored", "user_id", userID, "bytes", total)
		if quotaBytes > 0 {
			r.publishDBQuotaTransition(ctx, userID, total, quotaBytes,
				"db.quota.restored", "info", "Database writes restored",
				"Database usage dropped below 90% of the package disk quota; write privileges were restored.")
		}
	} else {
		r.log.Warn("db_quota_enforce: writes frozen at quota", "user_id", userID, "bytes", total, "quota", quotaBytes)
		r.publishDBQuotaTransition(ctx, userID, total, quotaBytes,
			"db.quota.frozen", "critical", "Database writes frozen at disk quota",
			"Database usage reached the package disk quota. INSERT/UPDATE/CREATE/ALTER/INDEX were revoked; SELECT and DELETE still work — free space (or upgrade the package) to restore writes.")
	}
}

func (r *Reconciler) publishDBQuotaTransition(ctx context.Context, userID string, total, quotaBytes int64, kind, sev, title, body string) {
	if r.notificationQueue == nil {
		return
	}
	_, _ = r.notificationQueue.Publish(ctx, notifications.Envelope{
		EventKind: kind,
		Severity:  sev,
		UserID:    userID,
		Title:     title,
		Body:      fmt.Sprintf("%s (usage %d MiB / quota %d MiB)", body, total>>20, quotaBytes>>20),
		Deeplink:  "/jabali-admin/users/" + userID,
	})
}
