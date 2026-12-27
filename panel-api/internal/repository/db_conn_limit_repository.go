package repository

import (
	"context"

	"gorm.io/gorm"
)

// DBConnLimitAccount is one hosting account, with what its MariaDB connection
// limit follows: its package's PHP worker cap and its PHP pools' workers.
type DBConnLimitAccount struct {
	Username   string
	HasPackage bool
	PackageCap uint64
	PoolSum    uint64
}

// DBConnLimitUser is one database user row and the hosting account that owns
// it ("" for an account without a username, such as an admin).
type DBConnLimitUser struct {
	Name  string
	Owner string
}

// DBConnLimitSnapshot is everything the connection-limit converger sends from.
// Either all of it is read or the pass does not run.
type DBConnLimitSnapshot struct {
	Accounts       []DBConnLimitAccount
	MariaDBUsers   []DBConnLimitUser
	PostgresUsers  []string
	MariaDBDBNames []string
}

// DBConnLimitRepository reads the rows the per-account database connection
// limits are computed from.
type DBConnLimitRepository interface {
	Snapshot(ctx context.Context) (*DBConnLimitSnapshot, error)
	// AccountFor reads one account by user id, for the create doors. It
	// returns (nil, nil) for an id with no username (an admin) or no row.
	AccountFor(ctx context.Context, userID string) (*DBConnLimitAccount, error)
}

type dbConnLimitRepo struct{ db *gorm.DB }

// dbConnLimitAccountSQL reads the hosting accounts with the package cap and the
// workers their PHP pools may run: the two numbers a MariaDB limit follows.
const dbConnLimitAccountSQL = "SELECT u.username AS username, (u.package_id IS NOT NULL) AS has_package, " +
	"COALESCE(hp.fpm_max_children_cap, 0) AS package_cap, " +
	"COALESCE((SELECT SUM(p.pm_max_children) FROM php_pools p WHERE p.user_id = u.id), 0) AS pool_sum " +
	"FROM users u LEFT JOIN hosting_packages hp ON hp.id = u.package_id " +
	"WHERE u.username IS NOT NULL AND u.username <> ''"

// NewDBConnLimitRepository returns a GORM-backed repo.
func NewDBConnLimitRepository(db *gorm.DB) DBConnLimitRepository {
	return &dbConnLimitRepo{db: db}
}

// Snapshot reads the hosting accounts (with their package cap and pool
// workers), the database user rows by engine and the MariaDB databases. Any
// failed read fails the whole call: a limit worked out from part of the data
// would put an account on the wrong number.
func (r *dbConnLimitRepo) Snapshot(ctx context.Context) (*DBConnLimitSnapshot, error) {
	db := r.db.WithContext(ctx)
	out := &DBConnLimitSnapshot{}

	var accounts []DBConnLimitAccount
	if err := db.Raw(dbConnLimitAccountSQL + " ORDER BY u.username ASC").Scan(&accounts).Error; err != nil {
		return nil, translate(err)
	}
	out.Accounts = accounts

	type userRow struct {
		Name   string
		Engine string
		Owner  *string
	}
	var users []userRow
	if err := db.Raw(
		"SELECT du.username AS name, du.engine AS engine, u.username AS owner " +
			"FROM database_users du LEFT JOIN users u ON u.id = du.user_id ORDER BY du.username ASC").
		Scan(&users).Error; err != nil {
		return nil, translate(err)
	}
	for _, u := range users {
		if u.Engine == "postgres" {
			out.PostgresUsers = append(out.PostgresUsers, u.Name)
			continue
		}
		owner := ""
		if u.Owner != nil {
			owner = *u.Owner
		}
		out.MariaDBUsers = append(out.MariaDBUsers, DBConnLimitUser{Name: u.Name, Owner: owner})
	}

	if err := db.Raw("SELECT name FROM `databases` WHERE engine = 'mariadb' ORDER BY name ASC").
		Scan(&out.MariaDBDBNames).Error; err != nil {
		return nil, translate(err)
	}
	return out, nil
}

// AccountFor reads one hosting account's limit inputs.
func (r *dbConnLimitRepo) AccountFor(ctx context.Context, userID string) (*DBConnLimitAccount, error) {
	var rows []DBConnLimitAccount
	if err := r.db.WithContext(ctx).Raw(dbConnLimitAccountSQL+" AND u.id = ?", userID).Scan(&rows).Error; err != nil {
		return nil, translate(err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}
