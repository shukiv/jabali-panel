package repository

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Reseller packages P2: the reseller's own package writes, at the SQL the
// repository emits (statement order, locks, column list). The MariaDB
// behaviour is in internal/db/reseller_packages_p2_integration_test.go.

var ownedUpdateColumns = []string{"name", "disk_quota_mb", "bandwidth_quota_mb", "ssh_enabled", "max_ftp_accounts", "updated_at"}

func expectOwnedLocks(mock sqlmock.Sqlmock, suspended bool, disk, bandwidth uint32) {
	mock.ExpectQuery("find base id").WillReturnRows(sqlmock.NewRows([]string{"id", "base_package_id"}).AddRow("pkg", "base"))
	mock.ExpectBegin()
	mock.ExpectQuery("lock reseller").WillReturnRows(sqlmock.NewRows([]string{"id", "is_reseller", "is_admin", "suspended"}).AddRow("reseller", true, false, suspended))
	if suspended {
		mock.ExpectRollback()
		return
	}
	mock.ExpectQuery("lock base").WillReturnRows(sqlmock.NewRows([]string{"id", "disk_quota_mb", "bandwidth_quota_mb"}).AddRow("base", 500, 500))
	mock.ExpectQuery("lock package").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "owner_reseller_id", "base_package_id", "disk_quota_mb", "bandwidth_quota_mb", "ssh_enabled", "max_ftp_accounts"}).
		AddRow("pkg", "Mine", "reseller", "base", disk, bandwidth, true, 3))
}

func ownedEdit(change func(p *models.HostingPackage), cols ...string) ResellerEditFunc {
	return func(_, current *models.HostingPackage) (*models.HostingPackage, []string, error) {
		out := *current
		change(&out)
		return &out, cols, nil
	}
}

// A raise locks the accounts on the package, writes, and then checks the
// totals; over the quota it is rolled back.
func TestResellerPackage_UpdateOwned_RaiseLocksThenWritesThenChecksTotals(t *testing.T) {
	for _, tc := range []struct {
		name          string
		change        func(p *models.HostingPackage)
		col           string
		disk, bw      uint64
		want          error
		wantCommitted bool
	}{
		{"disk over the quota", func(p *models.HostingPackage) { p.DiskQuotaMB = 200 }, "disk_quota_mb", 1001, 0, ErrQuotaDisk, false},
		{"disk within the quota", func(p *models.HostingPackage) { p.DiskQuotaMB = 200 }, "disk_quota_mb", 1000, 9999, nil, true},
		{"bandwidth over the quota", func(p *models.HostingPackage) { p.BandwidthQuotaMB = 200 }, "bandwidth_quota_mb", 0, 1001, ErrQuotaBandwidth, false},
		{"bandwidth within the quota", func(p *models.HostingPackage) { p.BandwidthQuotaMB = 200 }, "bandwidth_quota_mb", 9999, 1000, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, raw, seen := recordingPackageDB(t)
			defer raw.Close()
			expectOwnedLocks(mock, false, 100, 100)
			mock.ExpectQuery("lock users").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("c1").AddRow("c2"))
			mock.ExpectExec("write").WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery("quota").WillReturnRows(sqlmock.NewRows([]string{"reseller_id", "max_accounts", "max_disk_mb", "max_bandwidth_mb"}).AddRow("reseller", 10, 1000, 1000))
			mock.ExpectQuery("totals").WillReturnRows(sqlmock.NewRows([]string{"accounts", "disk", "bandwidth"}).AddRow(2, tc.disk, tc.bw))
			if tc.wantCommitted {
				mock.ExpectCommit()
			} else {
				mock.ExpectRollback()
			}

			out, cols, err := NewResellerPackageStore(db).UpdateOwned(context.Background(), "reseller", "pkg", ownedEdit(tc.change, tc.col), ownedUpdateColumns)
			require.NoError(t, mock.ExpectationsWereMet())
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				require.Nil(t, out)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{tc.col}, cols)
			require.NotNil(t, out)

			s := *seen
			require.Len(t, s, 8)
			require.NotContains(t, s[0], "FOR ", "the base id is found with a plain read, before the transaction")
			require.Contains(t, s[0], "owner_reseller_id = ?", "by id and owner, never by id alone")
			require.Contains(t, s[1], "`users`")
			require.Contains(t, s[1], "FOR UPDATE", "the reseller row is locked first")
			require.Contains(t, s[2], "LOCK IN SHARE MODE", "then the base, shared")
			require.Contains(t, s[3], "owner_reseller_id = ?")
			require.Contains(t, s[3], "FOR UPDATE", "then the package")
			require.Contains(t, s[4], "package_id = ?")
			require.Contains(t, s[4], "FOR UPDATE", "then the accounts on it")
			require.True(t, strings.HasPrefix(s[5], "UPDATE"), "every lock is taken before the write and the plain reads")
			require.Contains(t, s[6], "reseller_quotas")
			require.Contains(t, s[7], "SUM(p.disk_quota_mb)")
		})
	}
}

func TestResellerPackage_UpdateOwned_NoQuotaRowRefusesARaise(t *testing.T) {
	db, mock, raw, _ := recordingPackageDB(t)
	defer raw.Close()
	expectOwnedLocks(mock, false, 100, 100)
	mock.ExpectQuery("lock users").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectExec("write").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("quota").WillReturnRows(sqlmock.NewRows([]string{"reseller_id"}))
	mock.ExpectRollback()
	_, _, err := NewResellerPackageStore(db).UpdateOwned(context.Background(), "reseller", "pkg",
		ownedEdit(func(p *models.HostingPackage) { p.BandwidthQuotaMB = 200 }, "bandwidth_quota_mb"), ownedUpdateColumns)
	require.ErrorIs(t, err, ErrQuotaDisk)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A lowering edit never reads the quota, so it cannot be refused by it. It
// is written with the explicit column list, so "SSH off" and "FTP 0" reach
// the row.
func TestResellerPackage_UpdateOwned_LoweringSkipsTheQuotaAndWritesZeroValues(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	expectOwnedLocks(mock, false, 100, 100)
	mock.ExpectExec("write").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	out, cols, err := NewResellerPackageStore(db).UpdateOwned(context.Background(), "reseller", "pkg",
		ownedEdit(func(p *models.HostingPackage) { p.DiskQuotaMB, p.SSHEnabled, p.MaxFTPAccounts = 50, false, 0 }, "disk_quota_mb", "max_ftp_accounts", "ssh_enabled"), ownedUpdateColumns)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, []string{"disk_quota_mb", "max_ftp_accounts", "ssh_enabled"}, cols)
	require.False(t, out.SSHEnabled)
	require.False(t, out.UpdatedAt.IsZero())

	s := *seen
	require.Len(t, s, 5)
	write := s[4]
	require.True(t, strings.HasPrefix(write, "UPDATE"))
	for _, col := range ownedUpdateColumns {
		assert.Contains(t, write, "`"+col+"`=?", "zero values are written, not skipped")
	}
	require.NotContains(t, write, "owner_reseller_id`=")
	require.NotContains(t, write, "base_package_id`=")
}

func TestResellerPackage_UpdateOwned_NoChangedColumnWritesNothing(t *testing.T) {
	db, mock, raw, _ := recordingPackageDB(t)
	defer raw.Close()
	expectOwnedLocks(mock, false, 100, 100)
	mock.ExpectCommit()
	out, cols, err := NewResellerPackageStore(db).UpdateOwned(context.Background(), "reseller", "pkg", ownedEdit(func(*models.HostingPackage) {}), ownedUpdateColumns)
	require.NoError(t, err)
	require.Nil(t, cols)
	require.Equal(t, "Mine", out.Name)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerPackage_UpdateOwned_EditErrorComesBackAndWritesNothing(t *testing.T) {
	db, mock, raw, _ := recordingPackageDB(t)
	defer raw.Close()
	expectOwnedLocks(mock, false, 100, 100)
	mock.ExpectRollback()
	refused := errors.New("above the base")
	_, _, err := NewResellerPackageStore(db).UpdateOwned(context.Background(), "reseller", "pkg",
		func(_, _ *models.HostingPackage) (*models.HostingPackage, []string, error) { return nil, nil, refused }, ownedUpdateColumns)
	require.ErrorIs(t, err, refused)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Another reseller's package, an admin package and a missing id all find no
// row by (id, owner): ErrNotFound, and no transaction is opened.
func TestResellerPackage_WritesOnAPackageThatIsNotTheCallers_NotFoundWithoutATransaction(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	store := NewResellerPackageStore(db)

	mock.ExpectQuery("find base id").WillReturnRows(sqlmock.NewRows([]string{"id", "base_package_id"}))
	_, _, err := store.UpdateOwned(context.Background(), "reseller", "theirs", ownedEdit(func(p *models.HostingPackage) { p.Name = "x" }, "name"), ownedUpdateColumns)
	require.ErrorIs(t, err, ErrNotFound)

	mock.ExpectQuery("find base id").WillReturnRows(sqlmock.NewRows([]string{"id", "base_package_id"}))
	_, err = store.DeleteOwned(context.Background(), "reseller", "theirs")
	require.ErrorIs(t, err, ErrNotFound)

	mock.ExpectQuery("get").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	_, err = store.GetOwned(context.Background(), "reseller", "theirs")
	require.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, *seen, 3)
	for _, q := range *seen {
		require.Contains(t, q, "owner_reseller_id = ?", "every lookup is by id and owner")
	}
}

func TestResellerPackage_SuspendedResellerWritesNothing(t *testing.T) {
	db, mock, raw, _ := recordingPackageDB(t)
	defer raw.Close()
	store := NewResellerPackageStore(db)

	expectOwnedLocks(mock, true, 100, 100)
	_, _, err := store.UpdateOwned(context.Background(), "reseller", "pkg", ownedEdit(func(p *models.HostingPackage) { p.Name = "x" }, "name"), ownedUpdateColumns)
	require.ErrorIs(t, err, ErrResellerSuspended)

	expectOwnedLocks(mock, true, 100, 100)
	_, err = store.DeleteOwned(context.Background(), "reseller", "pkg")
	require.ErrorIs(t, err, ErrResellerSuspended)

	mock.ExpectBegin()
	mock.ExpectQuery("lock reseller").WillReturnRows(sqlmock.NewRows([]string{"id", "is_reseller", "is_admin", "suspended"}).AddRow("reseller", true, false, true))
	mock.ExpectRollback()
	_, err = store.CreateResellerPackage(context.Background(), "reseller", "base", func(*models.HostingPackage, string) (*models.HostingPackage, error) {
		t.Fatal("derive must not run for a suspended reseller")
		return nil, nil
	})
	require.ErrorIs(t, err, ErrResellerSuspended)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerPackage_DeleteOwned_RefusesWhileAnAccountIsOnIt(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	expectOwnedLocks(mock, false, 100, 100)
	mock.ExpectQuery("count users").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectRollback()
	_, err := NewResellerPackageStore(db).DeleteOwned(context.Background(), "reseller", "pkg")
	var inUse *PackageInUseError
	require.ErrorAs(t, err, &inUse)
	require.EqualValues(t, 1, inUse.Users)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Contains(t, (*seen)[4], "FOR UPDATE", "the count locks the accounts on the package")
}

func TestResellerPackage_DeleteOwned_DeletesAndReturnsThePackage(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	expectOwnedLocks(mock, false, 100, 100)
	mock.ExpectQuery("count users").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectExec("delete").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	got, err := NewResellerPackageStore(db).DeleteOwned(context.Background(), "reseller", "pkg")
	require.NoError(t, err)
	require.Equal(t, "Mine", got.Name)
	require.NoError(t, mock.ExpectationsWereMet())
	require.True(t, strings.HasPrefix((*seen)[5], "DELETE FROM `hosting_packages`"))
	require.Contains(t, (*seen)[5], "owner_reseller_id = ?")
}

// "Record has changed since last read" (1020) restarts the whole
// transaction, the read before it included.
func TestResellerPackage_UpdateOwned_RestartsOnARecordChangedError(t *testing.T) {
	db, mock, raw, _ := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectQuery("find base id").WillReturnRows(sqlmock.NewRows([]string{"id", "base_package_id"}).AddRow("pkg", "base"))
	mock.ExpectBegin()
	mock.ExpectQuery("lock reseller").WillReturnError(&mysqldriver.MySQLError{Number: 1020, Message: "Record has changed since last read in table 'users'"})
	mock.ExpectRollback()
	expectOwnedLocks(mock, false, 100, 100)
	mock.ExpectExec("write").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	runs := 0
	_, cols, err := NewResellerPackageStore(db).UpdateOwned(context.Background(), "reseller", "pkg", func(_, current *models.HostingPackage) (*models.HostingPackage, []string, error) {
		runs++
		out := *current
		out.Name = "Renamed"
		return &out, []string{"name"}, nil
	}, ownedUpdateColumns)
	require.NoError(t, err)
	require.Equal(t, []string{"name"}, cols)
	require.Equal(t, 1, runs)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerPackage_ListOwned_BaseNamesAndCountsInThreeQueries(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectQuery("packages").WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow("p1", "Alpha").AddRow("p2", "Beta"))
	mock.ExpectQuery("base names").WillReturnRows(sqlmock.NewRows([]string{"id", "base_name"}).AddRow("p1", "Tier 1").AddRow("p2", "Tier 2"))
	mock.ExpectQuery("counts").WillReturnRows(sqlmock.NewRows([]string{"package_id", "customers"}).AddRow("p2", 4))
	got, err := NewResellerPackageStore(db).ListOwned(context.Background(), "reseller")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, got, 2)
	require.Equal(t, "Alpha", got[0].Package.Name)
	require.Equal(t, "Tier 1", got[0].BaseName)
	require.EqualValues(t, 0, got[0].Customers)
	require.Equal(t, "Tier 2", got[1].BaseName)
	require.EqualValues(t, 4, got[1].Customers)
	require.Contains(t, (*seen)[0], "owner_reseller_id = ?")
	require.Contains(t, (*seen)[0], "ORDER BY name")
	require.Contains(t, (*seen)[2], "GROUP BY `package_id`")
}

// The lifecycle delete counts customers only after the package and account
// locks, and still refuses for customers before it refuses for accounts.
func TestReseller_DropOwnedPackages_LocksBeforeTheCustomerCount(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	mock.ExpectBegin()
	mock.ExpectQuery("lock reseller").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("reseller"))
	mock.ExpectQuery("lock packages").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("p1"))
	mock.ExpectQuery("lock users").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	mock.ExpectQuery("count customers").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectRollback()
	err := NewResellerRepository(db).DeleteOwnedPackages(context.Background(), "reseller")
	require.ErrorIs(t, err, ErrResellerHasCustomers)
	require.NoError(t, mock.ExpectationsWereMet())
	s := *seen
	require.Len(t, s, 4)
	for i := 0; i < 3; i++ {
		require.Contains(t, s[i], "FOR UPDATE")
	}
	require.Contains(t, s[3], "parent_user_id = ?")
	require.NotContains(t, s[3], "FOR UPDATE")
}

// A deadlock restarts SetCustomerPackage whole: the customer read before the
// transaction runs again too.
func TestReseller_SetCustomerPackage_RestartsOnADeadlock(t *testing.T) {
	db, mock, raw, seen := recordingPackageDB(t)
	defer raw.Close()
	customer := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "parent_user_id", "package_id"}).AddRow("customer", nil, "old")
	}
	mock.ExpectQuery("read customer").WillReturnRows(customer())
	mock.ExpectBegin()
	mock.ExpectQuery("lock customer").WillReturnError(&mysqldriver.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock"})
	mock.ExpectRollback()
	mock.ExpectQuery("read customer").WillReturnRows(customer())
	mock.ExpectBegin()
	mock.ExpectQuery("lock customer").WillReturnRows(customer())
	mock.ExpectExec("write").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	pkg := "new"
	require.NoError(t, NewResellerRepository(db).SetCustomerPackage(context.Background(), "customer", &pkg))
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, *seen, 5)
	require.NotContains(t, (*seen)[2], "FOR UPDATE", "the second run starts with the plain customer read again")
}
