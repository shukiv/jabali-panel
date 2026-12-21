//go:build integration

// Reseller package migration 000374 adds derived ownership and SQL backstops.
// Its down refuses before removing any schema while derived rows still exist.
package db

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	migratedb "github.com/golang-migrate/migrate/v4/database"
	"github.com/stretchr/testify/require"
)

func resellerPackagesVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_reseller_packages.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func TestResellerPackagesMigrationUpDownUpAndRefusal(t *testing.T) {
	dsn := ft264DSN(t)
	v := resellerPackagesVersion(t)
	migrateToExact(t, dsn, v-1)
	sqlDB := resellerRawDB(t, dsn)
	_, err := sqlDB.Exec(`INSERT INTO users (id,email,username,password_hash,created_at,updated_at) VALUES ('01HZPKGOWNER00000000000001','pkg-owner@example.com','pkg-owner','x',NOW(6),NOW(6))`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO hosting_packages (id,name,created_at,updated_at) VALUES ('01HZPKGBASE000000000000001','pkg-base',NOW(6),NOW(6))`)
	require.NoError(t, err)
	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	require.NoError(t, m.Migrate(v))
	for _, col := range []string{"owner_reseller_id", "base_package_id", "owner_key"} {
		var count int
		require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='hosting_packages' AND COLUMN_NAME=?`, col).Scan(&count))
		require.Equal(t, 1, count, col)
	}
	require.Equal(t, resellerColumn(t, sqlDB, "users", "id").collation, resellerColumn(t, sqlDB, "hosting_packages", "owner_reseller_id").collation)
	require.Equal(t, resellerColumn(t, sqlDB, "hosting_packages", "id").collation, resellerColumn(t, sqlDB, "hosting_packages", "base_package_id").collation)
	for _, fk := range []struct{ name, ref string }{{"fk_packages_owner", "users"}, {"fk_packages_base", "hosting_packages"}} {
		table, ref, onDelete, ok := resellerFK(t, sqlDB, fk.name)
		require.True(t, ok, fk.name)
		require.Equal(t, "hosting_packages", table)
		require.Equal(t, fk.ref, ref)
		require.Equal(t, "RESTRICT", onDelete)
	}
	var uniqueIndexColumns string
	require.NoError(t, sqlDB.QueryRow(`SELECT GROUP_CONCAT(COLUMN_NAME ORDER BY SEQ_IN_INDEX) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='hosting_packages' AND INDEX_NAME='ux_packages_owner_name' AND NON_UNIQUE=0`).Scan(&uniqueIndexColumns))
	require.Equal(t, "owner_key,name", uniqueIndexColumns)
	_, err = sqlDB.Exec(`INSERT INTO hosting_packages (id,name,owner_reseller_id,base_package_id,created_at,updated_at) VALUES ('01HZPKGDERIVED000000000001','pkg-derived','01HZPKGOWNER00000000000001','01HZPKGBASE000000000000001',NOW(6),NOW(6))`)
	require.NoError(t, err)
	err = m.Migrate(v - 1)
	var dbErr migratedb.Error
	require.ErrorAs(t, err, &dbErr)
	var mysqlErr *mysql.MySQLError
	require.ErrorAs(t, dbErr.OrigErr, &mysqlErr)
	require.Equal(t, "45000", string(mysqlErr.SQLState[:]))
	require.Equal(t, "cannot remove reseller package schema while reseller packages exist", mysqlErr.Message)
	require.True(t, resellerColumn(t, sqlDB, "hosting_packages", "owner_reseller_id").present, "down refusal must leave schema intact")
	require.True(t, resellerColumn(t, sqlDB, "hosting_packages", "base_package_id").present, "down refusal leaves base column")
	var triggerCount int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE() AND TRIGGER_NAME='trg_users_package_owner_update'`).Scan(&triggerCount))
	require.Equal(t, 1, triggerCount, "down refusal leaves trigger installed")
	var derivedCount int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM hosting_packages WHERE id='01HZPKGDERIVED000000000001'`).Scan(&derivedCount))
	require.Equal(t, 1, derivedCount, "down refusal must retain reseller data")
	version, dirty, err := m.Version()
	require.NoError(t, err)
	require.Equal(t, v-1, version)
	require.True(t, dirty)
	require.NoError(t, m.Force(int(v)))
	version, dirty, err = m.Version()
	require.NoError(t, err)
	require.Equal(t, v, version)
	require.False(t, dirty)
	closeM()
	_, err = sqlDB.Exec(`DELETE FROM hosting_packages WHERE id='01HZPKGDERIVED000000000001'`)
	require.NoError(t, err)
	m, closeM, err = newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v-1))
	require.False(t, resellerColumn(t, sqlDB, "hosting_packages", "owner_reseller_id").present)
	require.NoError(t, m.Migrate(v))
	require.True(t, resellerColumn(t, sqlDB, "hosting_packages", "owner_reseller_id").present)
}
