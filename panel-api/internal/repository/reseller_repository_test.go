package repository_test

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Reseller lite L1a: the SQL shape of the reseller repository. The behaviour
// on a real MariaDB (the customer rule, the foreign keys) is tested in
// internal/db/reseller_integration_test.go.

const (
	testResellerID = "01HZRESELLER00000000000001"
	testCustomerID = "01HZCUSTOMER00000000000001"
)

// The customer rule, in one statement: the account's parent, its own flags
// and the reseller row's flags.
const customerScopeSQL = "FROM users AS c JOIN users AS r ON r.id = c.parent_user_id " +
	"WHERE \\(?c.parent_user_id = \\? AND c.is_admin = \\? AND c.is_reseller = \\? AND r.is_reseller = \\? AND r.is_admin = \\?\\)?"

func TestResellerRepo_GetQuota_NoRowIsZero(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectQuery("SELECT \\* FROM `reseller_quotas` WHERE reseller_id = \\? LIMIT \\?").
		WithArgs(testResellerID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"reseller_id", "max_accounts", "max_disk_mb", "max_bandwidth_mb"}))

	q, err := repository.NewResellerRepository(gdb).GetQuota(context.Background(), testResellerID)
	require.NoError(t, err)
	require.Equal(t, models.ResellerQuota{ResellerID: testResellerID}, q)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerRepo_GetQuota_Row(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectQuery("SELECT \\* FROM `reseller_quotas` WHERE reseller_id = \\?").
		WithArgs(testResellerID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"reseller_id", "max_accounts", "max_disk_mb", "max_bandwidth_mb"}).
			AddRow(testResellerID, 5, 1024, 2048))

	q, err := repository.NewResellerRepository(gdb).GetQuota(context.Background(), testResellerID)
	require.NoError(t, err)
	require.Equal(t, models.ResellerQuota{ResellerID: testResellerID, MaxAccounts: 5, MaxDiskMB: 1024, MaxBandwidthMB: 2048}, q)
	require.NoError(t, mock.ExpectationsWereMet())
}

// SetQuota writes every column, zeros included, and replaces all three on a
// second write: a 0 must overwrite an old limit, not keep it.
func TestResellerRepo_SetQuota_UpsertsEveryColumn(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `reseller_quotas` \\(`reseller_id`,`max_accounts`,`max_disk_mb`,`max_bandwidth_mb`\\) VALUES \\(\\?,\\?,\\?,\\?\\) "+
		"ON DUPLICATE KEY UPDATE `max_accounts`=VALUES\\(`max_accounts`\\),`max_disk_mb`=VALUES\\(`max_disk_mb`\\),`max_bandwidth_mb`=VALUES\\(`max_bandwidth_mb`\\)").
		WithArgs(testResellerID, uint32(0), uint64(0), uint64(0)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	require.NoError(t, repository.NewResellerRepository(gdb).SetQuota(context.Background(), models.ResellerQuota{ResellerID: testResellerID}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerRepo_AllowedPackages_NoneIsEmptyNotNil(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectQuery("SELECT `package_id` FROM `reseller_packages` WHERE reseller_id = \\? ORDER BY package_id").
		WithArgs(testResellerID).
		WillReturnRows(sqlmock.NewRows([]string{"package_id"}))

	got, err := repository.NewResellerRepository(gdb).AllowedPackages(context.Background(), testResellerID)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

// SetAllowedPackages deletes and inserts in one transaction, once per id.
func TestResellerRepo_SetAllowedPackages_ReplacesInOneTransaction(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `reseller_packages` WHERE reseller_id = \\?").
		WithArgs(testResellerID).
		WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectExec("INSERT INTO `reseller_packages` \\(`reseller_id`,`package_id`\\) VALUES \\(\\?,\\?\\),\\(\\?,\\?\\)$").
		WithArgs(testResellerID, "01HZPACKAGE000000000000001", testResellerID, "01HZPACKAGE000000000000002").
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(context.Background(), testResellerID,
		[]string{"01HZPACKAGE000000000000001", "01HZPACKAGE000000000000002", "01HZPACKAGE000000000000001"}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerRepo_SetAllowedPackages_EmptyClears(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `reseller_packages` WHERE reseller_id = \\?").
		WithArgs(testResellerID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(context.Background(), testResellerID, nil))
	require.NoError(t, mock.ExpectationsWereMet())
}

// A failed insert rolls the delete back: the old list stays.
func TestResellerRepo_SetAllowedPackages_InsertFailureRollsBack(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `reseller_packages`").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO `reseller_packages`").WillReturnError(errors.New("fk"))
	mock.ExpectRollback()

	err := repository.NewResellerRepository(gdb).SetAllowedPackages(context.Background(), testResellerID, []string{"01HZPACKAGE000000000000001"})
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Empty ids are refused (writes) or answered "none" (reads) without a query.
func TestResellerRepo_EmptyIDs_NoQuery(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewResellerRepository(gdb)
	ctx := context.Background()

	require.ErrorIs(t, repo.SetQuota(ctx, models.ResellerQuota{MaxAccounts: 3}), repository.ErrResellerIDRequired)
	require.ErrorIs(t, repo.SetAllowedPackages(ctx, "", []string{"01HZPACKAGE000000000000001"}), repository.ErrResellerIDRequired)
	require.ErrorIs(t, repo.SetAllowedPackages(ctx, testResellerID, []string{""}), repository.ErrPackageIDRequired)

	q, err := repo.GetQuota(ctx, "")
	require.NoError(t, err)
	require.Equal(t, models.ResellerQuota{}, q)
	pk, err := repo.AllowedPackages(ctx, "")
	require.NoError(t, err)
	require.Equal(t, []string{}, pk)

	for _, c := range []struct{ reseller, user string }{{"", testCustomerID}, {testResellerID, ""}, {"", ""}} {
		ok, err := repo.IsCustomerOf(ctx, c.reseller, c.user)
		require.NoError(t, err)
		require.False(t, ok)
	}
	ids, err := repo.CustomerIDs(ctx, "")
	require.NoError(t, err)
	require.Equal(t, []string{}, ids)
	n, err := repo.CountCustomers(ctx, "")
	require.NoError(t, err)
	require.Zero(t, n)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerRepo_IsCustomerOf_Shape(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectQuery("SELECT count\\(\\*\\) "+customerScopeSQL+" AND c.id = \\?$").
		WithArgs(testResellerID, false, false, true, false, testCustomerID).
		WillReturnRows(sqlmock.NewRows([]string{"count(*)"}).AddRow(1))

	ok, err := repository.NewResellerRepository(gdb).IsCustomerOf(context.Background(), testResellerID, testCustomerID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerRepo_CustomerIDs_NoneIsEmptyNotNil(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectQuery("SELECT `c`.`id` "+customerScopeSQL+" ORDER BY c.id$").
		WithArgs(testResellerID, false, false, true, false).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	got, err := repository.NewResellerRepository(gdb).CustomerIDs(context.Background(), testResellerID)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestResellerRepo_CountCustomers_Shape(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	mock.ExpectQuery("SELECT count\\(\\*\\) "+customerScopeSQL+"$").
		WithArgs(testResellerID, false, false, true, false).
		WillReturnRows(sqlmock.NewRows([]string{"count(*)"}).AddRow(4))

	n, err := repository.NewResellerRepository(gdb).CountCustomers(context.Background(), testResellerID)
	require.NoError(t, err)
	require.Equal(t, int64(4), n)
	require.NoError(t, mock.ExpectationsWereMet())
}

// userRepo.Update is a request path (PATCH /users/:id): its column allowlist
// must not write is_reseller or parent_user_id, even when the struct it is
// handed carries them.
func TestUserRepository_Update_NeverWritesResellerColumns(t *testing.T) {
	t.Parallel()
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()

	parent := testResellerID
	u := &models.User{
		ID:           testCustomerID,
		Email:        "c@example.com",
		IsReseller:   true,
		ParentUserID: &parent,
	}

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `users` SET `email`=\\?,`name_first`=\\?,`name_last`=\\?,`password_hash`=\\?,`package_id`=\\?,`linux_uid`=\\?,`updated_at`=\\? WHERE `id` = \\?$").
		WithArgs(u.Email, u.NameFirst, u.NameLast, u.PasswordHash, u.PackageID, u.LinuxUID, sqlmock.AnyArg(), u.ID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	require.NoError(t, repository.NewUserRepository(gdb).Update(context.Background(), u))
	require.NoError(t, mock.ExpectationsWereMet())
}
