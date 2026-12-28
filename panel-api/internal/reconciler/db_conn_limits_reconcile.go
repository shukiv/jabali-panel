package reconciler

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbconnlimit"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbreserve"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbshadow"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// WithDBConnLimits wires the per-account database connection-limit pass. nil
// disables it.
func (r *Reconciler) WithDBConnLimits(repo repository.DBConnLimitRepository) *Reconciler {
	r.dbConnLimits = repo
	return r
}

type dbConnLimitMariaEntry struct {
	User  string `json:"user"`
	Limit int    `json:"limit"`
}

type dbConnLimitPGEntry struct {
	Role  string `json:"role"`
	Limit int    `json:"limit"`
}

// dbConnLimitPayload is the Agent's db.connection_limits.apply params.
type dbConnLimitPayload struct {
	MariaDB  []dbConnLimitMariaEntry `json:"mariadb"`
	Postgres []dbConnLimitPGEntry    `json:"postgres"`
}

// buildDBConnLimitPayload works out every limit the Agent is sent:
//   - each database user row: its owner's MariaDB limit, or the PostgreSQL
//     setting;
//   - each hosting account's <username>_mysqladmin (MariaDB limit) and
//     <username>_pgadmin (PostgreSQL setting; the Agent skips a missing one);
//   - jb_s_<database> for every MariaDB database, at the load-account limit.
//
// A name that internal/dbreserve holds for the server's own accounts is never
// sent, except the jb_s_ load account the one rule above makes. The lists are
// sorted and free of duplicates, so an unchanged database gives the same
// payload and PhaseDBConnLimits sends nothing. pgLimit <= 0 leaves every
// PostgreSQL entry out.
func buildDBConnLimitPayload(snap *repository.DBConnLimitSnapshot, pgLimit int) dbConnLimitPayload {
	maria := map[string]int{}
	pg := map[string]int{}
	owned := map[string]int{}
	for _, a := range snap.Accounts {
		l := dbconnlimit.MariaDB(a.HasPackage, a.PackageCap, a.PoolSum)
		owned[a.Username] = l
		if name, ok := dbshadow.MysqladminUser(a.Username); ok {
			maria[name] = l
		}
		if name, ok := dbshadow.PgadminUser(a.Username); ok && pgLimit > 0 {
			pg[name] = pgLimit
		}
	}
	// An owner with no username (an admin) or no row has no worker count: the
	// floor, which the Agent's own rule treats the same way.
	floor := dbconnlimit.MariaDB(false, 0, 0)
	for _, u := range snap.MariaDBUsers {
		if dbreserve.User(u.Name) {
			continue
		}
		l, ok := owned[u.Owner]
		if !ok {
			l = floor
		}
		if _, dup := maria[u.Name]; !dup {
			maria[u.Name] = l
		}
	}
	for _, name := range snap.MariaDBDBNames {
		shadow := dbshadow.ScopedLoadUser(name)
		if dbshadow.ScopedLoadName.MatchString(shadow) {
			maria[shadow] = dbconnlimit.LoadAccountLimit
		}
	}
	if pgLimit > 0 {
		for _, name := range snap.PostgresUsers {
			if !dbreserve.User(name) {
				pg[name] = pgLimit
			}
		}
	}

	out := dbConnLimitPayload{MariaDB: []dbConnLimitMariaEntry{}, Postgres: []dbConnLimitPGEntry{}}
	for name, l := range maria {
		out.MariaDB = append(out.MariaDB, dbConnLimitMariaEntry{User: name, Limit: l})
	}
	for name, l := range pg {
		out.Postgres = append(out.Postgres, dbConnLimitPGEntry{Role: name, Limit: l})
	}
	sort.Slice(out.MariaDB, func(i, j int) bool { return out.MariaDB[i].User < out.MariaDB[j].User })
	sort.Slice(out.Postgres, func(i, j int) bool { return out.Postgres[i].Role < out.Postgres[j].Role })
	return out
}

// reconcileDBConnLimits puts a connection limit on every tenant database
// account, so one tenant cannot hold every connection and take the panel,
// sign-in, DNS and mail down with it. The limit is per account (see
// dbconnlimit.MariaDB) and is worked out again on every pass, so a package or
// pool change converges within one pass. The Agent changes only an account
// whose limit differs, with an ALTER that touches nothing else.
//
// PhaseDBConnLimits sends on a changed payload and otherwise every 15 minutes.
// Any failed read (rows or settings) skips the pass: a limit from part of the
// data would put an account on the wrong number.
func (r *Reconciler) reconcileDBConnLimits(ctx context.Context) {
	if r.agent == nil || r.dbConnLimits == nil || r.serverSettings == nil {
		return
	}
	settings, err := r.settingsGet(ctx)
	if err != nil || settings == nil {
		r.log.Warn("db-conn-limits: server settings unreadable; pass skipped", "error", err)
		return
	}
	snap, err := r.dbConnLimits.Snapshot(ctx)
	if err != nil {
		r.log.Warn("db-conn-limits: rows unreadable; pass skipped", "error", err)
		return
	}
	pgLimit := 0
	if settings.PostgresEnabled {
		if n, ok := dbconnlimit.Postgres(settings.PostgresMaxConnectionsPerUser); ok {
			pgLimit = n
		}
	}
	params := buildDBConnLimitPayload(snap, pgLimit)
	if len(params.MariaDB) == 0 && len(params.Postgres) == 0 {
		return
	}

	_, _ = r.project(ctx, PhaseDBConnLimits, "all", fingerprint(params), false, func() error {
		callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		raw, err := r.agent.Call(callCtx, "db.connection_limits.apply", params)
		if err != nil {
			r.log.Warn("db-conn-limits: agent apply failed; will retry next tick", "error", err)
			return err
		}
		var resp struct {
			Changed []string `json:"changed"`
			Skipped []string `json:"skipped"`
			Failed  []string `json:"failed"`
		}
		if json.Unmarshal(raw, &resp) == nil {
			r.log.Info("db-conn-limits: pass done", "changed", len(resp.Changed), "skipped", len(resp.Skipped), "failed", len(resp.Failed))
			if len(resp.Failed) > 0 {
				r.log.Warn("db-conn-limits: accounts not limited", "failed", resp.Failed)
			}
		}
		return nil
	})
}
