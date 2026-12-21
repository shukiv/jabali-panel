//go:build integration

// Migration package_fpm_cap_zero stores 20 in every hosting package whose PHP
// worker cap was 0, admin and reseller packages alike. Its down changes nothing.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run PackageFpmCapZero
package db

import (
	"database/sql"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func packageFpmCapZeroVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(migrationsFS, "migrations/*_package_fpm_cap_zero.up.sql")
	require.NoError(t, err)
	require.Len(t, names, 1)
	n, err := strconv.ParseUint(strings.SplitN(strings.TrimPrefix(names[0], "migrations/"), "_", 2)[0], 10, 32)
	require.NoError(t, err)
	return uint(n)
}

func packageFpmCap(t *testing.T, sqlDB *sql.DB, id string) int {
	t.Helper()
	var v int
	require.NoError(t, sqlDB.QueryRow(`SELECT fpm_max_children_cap FROM hosting_packages WHERE id = ?`, id).Scan(&v))
	return v
}

func TestPackageFpmCapZero_UpDown(t *testing.T) {
	dsn := ft264DSN(t)
	v := packageFpmCapZeroVersion(t)
	migrateToExact(t, dsn, v-1)
	sqlDB := resellerRawDB(t, dsn)

	const (
		reseller = "01HZCAPRESELLER00000000001"
		baseZero = "01HZCAPBASEZERO00000000001"
		derived  = "01HZCAPDERIVED000000000001"
		base64   = "01HZCAPBASE64000000000001A"
	)
	_, err := sqlDB.Exec(`INSERT INTO users (id,email,username,password_hash,is_reseller,created_at,updated_at) VALUES (?,'cap-reseller@example.com','cap-reseller','x',1,NOW(6),NOW(6))`, reseller)
	require.NoError(t, err)
	// An admin package with cap 0, a reseller package derived from it that
	// copied the 0, and an admin package with a real cap.
	_, err = sqlDB.Exec(`INSERT INTO hosting_packages (id,name,fpm_max_children_cap,created_at,updated_at) VALUES (?,'cap-base-zero',0,NOW(6),NOW(6))`, baseZero)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO hosting_packages (id,name,owner_reseller_id,base_package_id,fpm_max_children_cap,created_at,updated_at) VALUES (?,'cap-derived',?,?,0,NOW(6),NOW(6))`, derived, reseller, baseZero)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO hosting_packages (id,name,fpm_max_children_cap,created_at,updated_at) VALUES (?,'cap-base-64',64,NOW(6),NOW(6))`, base64)
	require.NoError(t, err)

	m, closeM, err := newMigrator(dsn)
	require.NoError(t, err)
	defer closeM()
	require.NoError(t, m.Migrate(v))
	require.Equal(t, 20, packageFpmCap(t, sqlDB, baseZero))
	require.Equal(t, 20, packageFpmCap(t, sqlDB, derived))
	require.Equal(t, 64, packageFpmCap(t, sqlDB, base64))
	require.Equal(t, packageFpmCap(t, sqlDB, baseZero), packageFpmCap(t, sqlDB, derived), "a reseller package keeps the cap of its base")
	// The ownership of the reseller package is untouched by the UPDATE.
	var owner, base string
	require.NoError(t, sqlDB.QueryRow(`SELECT owner_reseller_id, base_package_id FROM hosting_packages WHERE id = ?`, derived).Scan(&owner, &base))
	require.Equal(t, reseller, owner)
	require.Equal(t, baseZero, base)

	require.NoError(t, m.Migrate(v-1))
	require.Equal(t, 20, packageFpmCap(t, sqlDB, baseZero))
	require.Equal(t, 20, packageFpmCap(t, sqlDB, derived))
	require.Equal(t, 64, packageFpmCap(t, sqlDB, base64))
}
