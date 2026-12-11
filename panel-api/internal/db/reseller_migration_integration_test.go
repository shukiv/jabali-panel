//go:build integration

// Reseller lite L1a's migration: users gets is_reseller (0 for every existing
// account) and parent_user_id (NULL) with a RESTRICT foreign key, the two
// reseller tables arrive with cascading foreign keys, the down removes all of
// it, and up applies again.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run ResellerLite

package db

import (
	"database/sql"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func resellerLiteVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_reseller_lite.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func resellerRawDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	driverDSN, err := ToDriverDSN(dsn)
	require.NoError(t, err)
	sqlDB, err := openRawSQL(driverDSN)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB
}

type resellerCol struct {
	present                       bool
	colType, def, null, collation string
}

func resellerColumn(t *testing.T, sqlDB *sql.DB, table, column string) resellerCol {
	t.Helper()
	var c resellerCol
	err := sqlDB.QueryRow(`SELECT COLUMN_TYPE, COALESCE(COLUMN_DEFAULT, ''), IS_NULLABLE, COALESCE(COLLATION_NAME, '')
		FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ?`,
		table, column).Scan(&c.colType, &c.def, &c.null, &c.collation)
	if err == sql.ErrNoRows {
		return c
	}
	require.NoError(t, err)
	c.present = true
	return c
}

// resellerFK returns the foreign key's table, referenced table and delete rule.
func resellerFK(t *testing.T, sqlDB *sql.DB, name string) (table, ref, onDelete string, ok bool) {
	t.Helper()
	err := sqlDB.QueryRow(`SELECT TABLE_NAME, REFERENCED_TABLE_NAME, DELETE_RULE
		FROM information_schema.REFERENTIAL_CONSTRAINTS WHERE CONSTRAINT_SCHEMA = DATABASE() AND CONSTRAINT_NAME = ?`,
		name).Scan(&table, &ref, &onDelete)
	if err == sql.ErrNoRows {
		return "", "", "", false
	}
	require.NoError(t, err)
	return table, ref, onDelete, true
}

func TestResellerLite_UpDownUp(t *testing.T) {
	dsn := ft264DSN(t)
	v := resellerLiteVersion(t)
	migrateToExact(t, dsn, v-1)
	sqlDB := resellerRawDB(t, dsn)

	// An account that exists before the migration.
	_, err := sqlDB.Exec(`INSERT INTO users (id, email, username, password_hash, created_at, updated_at)
		VALUES ('01HZOLDUSER000000000000001', 'old@example.com', 'olduser', 'x', NOW(6), NOW(6))`)
	require.NoError(t, err)

	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v))

	isReseller := resellerColumn(t, sqlDB, "users", "is_reseller")
	require.True(t, isReseller.present)
	require.Equal(t, "tinyint(1)", isReseller.colType)
	require.Equal(t, "0", isReseller.def)
	require.Equal(t, "NO", isReseller.null)

	parent := resellerColumn(t, sqlDB, "users", "parent_user_id")
	require.True(t, parent.present)
	require.Equal(t, "char(26)", parent.colType)
	require.Equal(t, "YES", parent.null)
	require.Equal(t, resellerColumn(t, sqlDB, "users", "id").collation, parent.collation,
		"parent_user_id must have users.id's collation (errno 150 otherwise)")

	var oldReseller int
	var oldParent sql.NullString
	require.NoError(t, sqlDB.QueryRow(`SELECT is_reseller, parent_user_id FROM users WHERE id = '01HZOLDUSER000000000000001'`).
		Scan(&oldReseller, &oldParent))
	require.Zero(t, oldReseller, "an existing account must not become a reseller")
	require.False(t, oldParent.Valid, "an existing account must have no reseller")

	for _, c := range []struct{ table, column string }{
		{"reseller_quotas", "max_accounts"},
		{"reseller_quotas", "max_disk_mb"},
		{"reseller_quotas", "max_bandwidth_mb"},
	} {
		col := resellerColumn(t, sqlDB, c.table, c.column)
		require.True(t, col.present, c.column)
		require.Equal(t, "0", col.def, c.column)
		require.Equal(t, "NO", col.null, c.column)
	}
	require.Equal(t, "int(10) unsigned", resellerColumn(t, sqlDB, "reseller_quotas", "max_accounts").colType)
	require.Equal(t, "bigint(20) unsigned", resellerColumn(t, sqlDB, "reseller_quotas", "max_disk_mb").colType)
	for _, c := range []struct{ table, column, ref string }{
		{"reseller_quotas", "reseller_id", "users"},
		{"reseller_packages", "reseller_id", "users"},
		{"reseller_packages", "package_id", "hosting_packages"},
	} {
		require.Equal(t, resellerColumn(t, sqlDB, c.ref, "id").collation, resellerColumn(t, sqlDB, c.table, c.column).collation,
			"%s.%s collation", c.table, c.column)
	}

	for _, fk := range []struct{ name, table, ref, onDelete string }{
		{"fk_users_parent", "users", "users", "RESTRICT"},
		{"fk_reseller_quotas_reseller", "reseller_quotas", "users", "CASCADE"},
		{"fk_reseller_packages_reseller", "reseller_packages", "users", "CASCADE"},
		{"fk_reseller_packages_package", "reseller_packages", "hosting_packages", "CASCADE"},
	} {
		table, ref, onDelete, ok := resellerFK(t, sqlDB, fk.name)
		require.True(t, ok, fk.name)
		require.Equal(t, fk.table, table, fk.name)
		require.Equal(t, fk.ref, ref, fk.name)
		require.Equal(t, fk.onDelete, onDelete, fk.name)
	}
	for _, table := range []string{"reseller_quotas", "reseller_packages"} {
		var engine, collation string
		require.NoError(t, sqlDB.QueryRow(`SELECT ENGINE, TABLE_COLLATION FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?`, table).Scan(&engine, &collation))
		require.Equal(t, "InnoDB", engine, table)
		require.Equal(t, "utf8mb4_unicode_ci", collation, table)
	}

	require.NoError(t, m.Migrate(v-1), "down from %d", v)
	require.False(t, resellerColumn(t, sqlDB, "users", "is_reseller").present)
	require.False(t, resellerColumn(t, sqlDB, "users", "parent_user_id").present)
	_, _, _, ok := resellerFK(t, sqlDB, "fk_users_parent")
	require.False(t, ok)
	for _, table := range []string{"reseller_quotas", "reseller_packages"} {
		exists, err := tableExists(sqlDB, table)
		require.NoError(t, err)
		require.False(t, exists, table)
	}

	require.NoError(t, m.Migrate(v), "up to %d again", v)
}
