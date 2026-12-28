// Package dbconnlimit holds the connection limits the panel puts on database
// accounts, so the REST and CLI create doors and the reconciler's converger
// compute the same number.
//
// One tenant account must not hold every database connection: the server has
// a fixed number, and the panel, sign-in, DNS and mail share it with every
// site. A limit is per account, so a busy tenant cannot raise another's.
package dbconnlimit

const (
	// TenantFloor is the fewest connections a tenant's MariaDB account may
	// keep open at once.
	TenantFloor = 50
	// PoolHeadroom is added to the PHP workers an account may run, for the
	// panel's own tools, cron and CLI scripts.
	PoolHeadroom = 10
	// LoadAccountLimit is the limit of the per-database restore account
	// jb_s_<database>: one dump load needs a few connections at most.
	LoadAccountLimit = 4
	// MaxLimit is the highest limit the panel or the agent accepts.
	MaxLimit = 10000
)

// MariaDB returns the connection limit of one hosting account's MariaDB
// database users and phpMyAdmin sign-in account:
//
//	max(50, package PHP worker cap + 10 when the account has a package,
//	    sum of its PHP pools' pm_max_children + 10)
//
// A worker holds one database connection at a time, so the limit follows what
// the account may run. An account without a package has no cap, so only its
// pools count.
func MariaDB(hasPackage bool, packageCap, poolSum uint64) int {
	limit := uint64(TenantFloor)
	if hasPackage && packageCap+PoolHeadroom > limit {
		limit = packageCap + PoolHeadroom
	}
	if poolSum+PoolHeadroom > limit {
		limit = poolSum + PoolHeadroom
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	return int(limit)
}

// Postgres returns the CONNECTION LIMIT for a tenant's PostgreSQL roles from
// the stored per-user setting, and false when the setting holds no usable
// value (0 would lock every role out, so it is never sent).
func Postgres(setting uint16) (int, bool) {
	if setting == 0 {
		return 0, false
	}
	n := int(setting)
	if n > MaxLimit {
		n = MaxLimit
	}
	return n, true
}
