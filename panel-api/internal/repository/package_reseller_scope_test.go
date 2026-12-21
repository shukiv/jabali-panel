package repository

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Reseller packages P1b: the admin scope and the admin update's re-sync, at
// the SQL the repository emits. The MariaDB behaviour is in
// internal/db/reseller_packages_p1b_integration_test.go.

// recordingPackageDB accepts every statement and records its SQL, so a test
// can assert on what was sent without pinning GORM's column order.
func recordingPackageDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock, *sql.DB, *[]string) {
	t.Helper()
	var seen []string
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, actual string) error {
		seen = append(seen, actual)
		return nil
	})))
	require.NoError(t, err)
	mock.ExpectQuery("version").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: false}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	seen = nil
	return gdb, mock, raw, &seen
}

func TestPackage_ListAdmin_ScopesCountAndRowsToAdminPackages(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectQuery("count").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery("rows").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("p1"))

	pkgs, total, err := NewPackageRepository(db).ListAdmin(context.Background(), ListOptions{Limit: 10})
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, pkgs, 1)
	require.Len(t, *seen, 2)
	for _, q := range *seen {
		require.Contains(t, q, "owner_reseller_id IS NULL", "both the count and the rows are admin-scoped")
	}
}

// List stays unscoped: the server-wide sweeps must reach users on reseller packages.
func TestPackage_List_IsNotScoped(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectQuery("count").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	mock.ExpectQuery("rows").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("p1").AddRow("p2"))

	_, _, err := NewPackageRepository(db).List(context.Background(), ListOptions{Limit: 10})
	require.NoError(t, err)
	for _, q := range *seen {
		require.NotContains(t, q, "owner_reseller_id")
	}
}

func TestPackage_FindByName_MatchesAdminPackagesOnly(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectQuery("find").WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow("p1", "Small"))

	p, err := NewPackageRepository(db).FindByName(context.Background(), "Small")
	require.NoError(t, err)
	require.Equal(t, "p1", p.ID)
	require.Len(t, *seen, 1)
	require.Contains(t, (*seen)[0], "owner_reseller_id IS NULL")
}

func TestPackage_Update_RefusesAResellerPackageBeforeAnyWrite(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectBegin()
	mock.ExpectQuery("lock").WillReturnRows(sqlmock.NewRows([]string{"id", "owner_reseller_id", "base_package_id"}).AddRow("p1", "reseller", "base"))
	mock.ExpectRollback()

	err := NewPackageRepository(db).Update(context.Background(), &models.HostingPackage{ID: "p1", Name: "x", UpdatedAt: time.Now()})
	require.ErrorIs(t, err, ErrResellerPackage)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, *seen, 1, "only the lock: no UPDATE was sent")
	require.Contains(t, (*seen)[0], "FOR UPDATE")
}

func TestPackage_Delete_RefusesAResellerPackage(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectBegin()
	mock.ExpectQuery("lock").WillReturnRows(sqlmock.NewRows([]string{"id", "owner_reseller_id", "base_package_id"}).AddRow("p1", "reseller", "base"))
	mock.ExpectRollback()

	err := NewPackageRepository(db).Delete(context.Background(), "p1")
	require.ErrorIs(t, err, ErrResellerPackage)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, *seen, 1, "only the lock: no DELETE was sent")
}

// A base with derived packages is never written without a re-sync: the
// derived packages would keep the old copied policy.
func TestPackage_Update_WithoutResyncRefusesABaseWithDerivedPackages(t *testing.T) {
	db, mock, raw, _ := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectBegin()
	mock.ExpectQuery("lock base").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("base"))
	mock.ExpectExec("write base").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("lock derived").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "base_package_id"}).AddRow("d1", "Derived", "base"))
	mock.ExpectRollback()

	err := NewPackageRepository(db).Update(context.Background(), &models.HostingPackage{ID: "base", Name: "x", UpdatedAt: time.Now()})
	require.ErrorIs(t, err, ErrResyncRequired)
	require.NoError(t, mock.ExpectationsWereMet(), "the base write is rolled back")
}

// The re-sync writes each changed derived package with the explicit column
// list, so a value lowered to zero (SSH off, FTP 0) is written, not skipped
// as a GORM zero value; an unchanged derived package is not written.
func TestPackage_UpdateWithResync_LocksBaseThenDerivedAndWritesZeroValues(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectBegin()
	mock.ExpectQuery("lock base").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("base"))
	mock.ExpectExec("write base").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("lock derived").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "base_package_id", "ssh_enabled", "max_ftp_accounts"}).
		AddRow("d1", "Changed", "base", true, 3).AddRow("d2", "Unchanged", "base", false, 0))
	mock.ExpectQuery("re-read base").WillReturnRows(sqlmock.NewRows([]string{"id", "ssh_enabled", "max_ftp_accounts"}).AddRow("base", false, 0))
	mock.ExpectExec("write d1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	var gotBase []bool
	resync := func(base, derived *models.HostingPackage) (*models.HostingPackage, []string) {
		gotBase = append(gotBase, base.SSHEnabled)
		out := *derived
		if !derived.SSHEnabled {
			return &out, nil
		}
		out.SSHEnabled, out.MaxFTPAccounts = false, 0
		return &out, []string{"max_ftp_accounts", "ssh_enabled"}
	}
	// The caller's struct says SSH on; the stored base (re-read) says off.
	changes, err := NewPackageRepository(db).UpdateWithResync(context.Background(),
		&models.HostingPackage{ID: "base", Name: "x", SSHEnabled: true, UpdatedAt: time.Now()},
		resync, []string{"ssh_enabled", "max_ftp_accounts", "updated_at"})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, []DerivedChange{{ID: "d1", Name: "Changed", Columns: []string{"max_ftp_accounts", "ssh_enabled"}}}, changes)
	require.Equal(t, []bool{false, false}, gotBase, "the re-sync reads the base as stored, not the caller's struct")

	require.Len(t, *seen, 5)
	require.Contains(t, (*seen)[0], "FOR UPDATE", "the base is locked first")
	require.Contains(t, (*seen)[2], "base_package_id")
	require.Contains(t, (*seen)[2], "FOR UPDATE", "then the derived packages")
	write := (*seen)[4]
	require.True(t, strings.HasPrefix(write, "UPDATE"))
	require.Contains(t, write, "`ssh_enabled`=?", "false is written")
	require.Contains(t, write, "`max_ftp_accounts`=?", "0 is written")
	require.NotContains(t, write, "owner_reseller_id")
	require.NotContains(t, write, "base_package_id")
}
