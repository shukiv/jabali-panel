//go:build integration

// Reseller lite L1a on a real MariaDB: the customer rule of the reseller
// repository, the reseller totals and allowed packages, the foreign keys
// (a reseller with customers cannot be deleted; one without has its rows
// removed with it), and the user update path that must never write the new
// columns.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-api/internal/db/ -run Reseller

package db_test

import (
	"context"
	"errors"
	"sort"
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/db"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func resellerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := testDSN(t)
	resetSchema(t, dsn)
	gdb, err := db.Open(db.Options{DSN: dsn, Silent: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, _ := gdb.DB(); sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

// seedAccount inserts an account straight through the repository (the only
// way to set the reseller columns in L1a) and returns its id.
func seedAccount(t *testing.T, gdb *gorm.DB, name string, admin, reseller bool, parent *string) string {
	t.Helper()
	id := ids.NewULID()
	uname := name
	require.NoError(t, repository.NewUserRepository(gdb).Create(context.Background(), &models.User{
		ID: id, Email: name + "@example.com", Username: &uname, PasswordHash: "x",
		IsAdmin: admin, IsReseller: reseller, ParentUserID: parent,
	}))
	return id
}

func seedPackage(t *testing.T, gdb *gorm.DB, name string) string {
	t.Helper()
	id := ids.NewULID()
	require.NoError(t, repository.NewPackageRepository(gdb).Create(context.Background(), &models.HostingPackage{ID: id, Name: name}))
	return id
}

func TestReseller_CustomerRule(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	repo := repository.NewResellerRepository(gdb)

	rA := seedAccount(t, gdb, "ra", false, true, nil)
	rB := seedAccount(t, gdb, "rb", false, true, nil)
	notReseller := seedAccount(t, gdb, "notr", false, false, nil)
	adminReseller := seedAccount(t, gdb, "adminr", true, true, nil)
	cA := seedAccount(t, gdb, "ca", false, false, &rA)
	cA2 := seedAccount(t, gdb, "ca2", false, false, &rA)
	cB := seedAccount(t, gdb, "cb", false, false, &rB)
	adminChild := seedAccount(t, gdb, "adminchild", true, false, &rA)
	resellerChild := seedAccount(t, gdb, "resellerchild", false, true, &rA)
	cNotReseller := seedAccount(t, gdb, "cnotr", false, false, &notReseller)
	cAdminReseller := seedAccount(t, gdb, "cadminr", false, false, &adminReseller)
	unknown := ids.NewULID()

	// The model reads the new columns back.
	got, err := repository.NewUserRepository(gdb).FindByID(ctx, cA)
	require.NoError(t, err)
	require.False(t, got.IsReseller)
	require.NotNil(t, got.ParentUserID)
	require.Equal(t, rA, *got.ParentUserID)
	got, err = repository.NewUserRepository(gdb).FindByID(ctx, rA)
	require.NoError(t, err)
	require.True(t, got.IsReseller)
	require.Nil(t, got.ParentUserID)

	for _, c := range []struct {
		name             string
		reseller, userID string
		want             bool
	}{
		{"real customer", rA, cA, true},
		{"second customer", rA, cA2, true},
		{"other reseller's customer", rA, cB, false},
		{"other reseller's customer, reversed", rB, cA, false},
		{"customer that is an admin", rA, adminChild, false},
		{"customer that is a reseller", rA, resellerChild, false},
		{"parent row is not a reseller", notReseller, cNotReseller, false},
		{"parent row is an admin", adminReseller, cAdminReseller, false},
		{"the reseller itself", rA, rA, false},
		{"empty reseller id", "", cA, false},
		{"empty user id", rA, "", false},
		{"both ids empty", "", "", false},
		{"unknown reseller id", unknown, cA, false},
		{"unknown user id", rA, unknown, false},
	} {
		ok, err := repo.IsCustomerOf(ctx, c.reseller, c.userID)
		require.NoError(t, err, c.name)
		require.Equal(t, c.want, ok, c.name)
	}

	wantA := []string{cA, cA2}
	sort.Strings(wantA)
	for _, c := range []struct {
		name     string
		reseller string
		want     []string
	}{
		{"reseller A", rA, wantA},
		{"reseller B", rB, []string{cB}},
		{"parent row is not a reseller", notReseller, []string{}},
		{"parent row is an admin", adminReseller, []string{}},
		{"a customer has no customers", cA, []string{}},
		{"unknown id", unknown, []string{}},
		{"empty id", "", []string{}},
	} {
		custIDs, err := repo.CustomerIDs(ctx, c.reseller)
		require.NoError(t, err, c.name)
		require.NotNil(t, custIDs, c.name)
		require.Equal(t, c.want, custIDs, c.name)

		n, err := repo.CountCustomers(ctx, c.reseller)
		require.NoError(t, err, c.name)
		require.Equal(t, int64(len(c.want)), n, c.name)
	}
}

func TestReseller_Quota(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	repo := repository.NewResellerRepository(gdb)
	rA := seedAccount(t, gdb, "ra", false, true, nil)

	q, err := repo.GetQuota(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, models.ResellerQuota{ResellerID: rA}, q, "no row = nothing allowed")

	set := models.ResellerQuota{ResellerID: rA, MaxAccounts: 5, MaxDiskMB: 10240, MaxBandwidthMB: 1 << 40}
	require.NoError(t, repo.SetQuota(ctx, set))
	q, err = repo.GetQuota(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, set, q)

	// Lowering to 0 overwrites: 0 = nothing allowed.
	require.NoError(t, repo.SetQuota(ctx, models.ResellerQuota{ResellerID: rA}))
	q, err = repo.GetQuota(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, models.ResellerQuota{ResellerID: rA}, q)

	require.Error(t, repo.SetQuota(ctx, models.ResellerQuota{ResellerID: ids.NewULID(), MaxAccounts: 1}),
		"a quota for an account that does not exist")
}

func TestReseller_AllowedPackages(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	repo := repository.NewResellerRepository(gdb)
	rA := seedAccount(t, gdb, "ra", false, true, nil)
	p1 := seedPackage(t, gdb, "Reseller P1")
	p2 := seedPackage(t, gdb, "Reseller P2")
	both := []string{p1, p2}
	sort.Strings(both)

	got, err := repo.AllowedPackages(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, []string{}, got)

	require.NoError(t, repo.SetAllowedPackages(ctx, rA, []string{p2, p1, p2}))
	got, err = repo.AllowedPackages(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, both, got)

	require.NoError(t, repo.SetAllowedPackages(ctx, rA, []string{p2}))
	got, err = repo.AllowedPackages(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, []string{p2}, got)

	// An unknown package fails the whole replace: the old list stays.
	require.Error(t, repo.SetAllowedPackages(ctx, rA, []string{p1, ids.NewULID()}))
	got, err = repo.AllowedPackages(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, []string{p2}, got)

	// Deleting a package removes it from every reseller's list.
	require.NoError(t, repository.NewPackageRepository(gdb).Delete(ctx, p2))
	got, err = repo.AllowedPackages(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, []string{}, got)

	require.NoError(t, repo.SetAllowedPackages(ctx, rA, []string{p1}))
	require.NoError(t, repo.SetAllowedPackages(ctx, rA, nil))
	got, err = repo.AllowedPackages(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, []string{}, got)
}

func countRows(t *testing.T, gdb *gorm.DB, table, resellerID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, gdb.Table(table).Where("reseller_id = ?", resellerID).Count(&n).Error)
	return n
}

func TestReseller_DeleteForeignKeys(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	users := repository.NewUserRepository(gdb)
	repo := repository.NewResellerRepository(gdb)
	pkg := seedPackage(t, gdb, "Reseller FK")

	// A reseller with a customer cannot be deleted (RESTRICT), and nothing of
	// it goes.
	rA := seedAccount(t, gdb, "ra", false, true, nil)
	cA := seedAccount(t, gdb, "ca", false, false, &rA)
	require.NoError(t, repo.SetQuota(ctx, models.ResellerQuota{ResellerID: rA, MaxAccounts: 3}))
	require.NoError(t, repo.SetAllowedPackages(ctx, rA, []string{pkg}))

	err := users.Delete(ctx, rA)
	require.Error(t, err)
	var my *mysqldriver.MySQLError
	require.True(t, errors.As(err, &my), "want a MariaDB error, got %v", err)
	require.Equal(t, uint16(1451), my.Number, "ER_ROW_IS_REFERENCED_2")
	_, err = users.FindByID(ctx, rA)
	require.NoError(t, err)
	require.Equal(t, int64(1), countRows(t, gdb, "reseller_quotas", rA))
	require.Equal(t, int64(1), countRows(t, gdb, "reseller_packages", rA))

	// Without customers it deletes, and its quota and package rows go with it.
	require.NoError(t, users.Delete(ctx, cA))
	require.NoError(t, users.Delete(ctx, rA))
	require.Zero(t, countRows(t, gdb, "reseller_quotas", rA))
	require.Zero(t, countRows(t, gdb, "reseller_packages", rA))

	rC := seedAccount(t, gdb, "rc", false, true, nil)
	require.NoError(t, repo.SetQuota(ctx, models.ResellerQuota{ResellerID: rC, MaxAccounts: 3}))
	require.NoError(t, repo.SetAllowedPackages(ctx, rC, []string{pkg}))
	require.NoError(t, users.Delete(ctx, rC))
	require.Zero(t, countRows(t, gdb, "reseller_quotas", rC))
	require.Zero(t, countRows(t, gdb, "reseller_packages", rC))

	// A customer cannot point at an account that does not exist.
	missing := ids.NewULID()
	uname := "orphan"
	require.Error(t, users.Create(ctx, &models.User{
		ID: ids.NewULID(), Email: "orphan@example.com", Username: &uname, PasswordHash: "x", ParentUserID: &missing,
	}))
}

// userRepo.Update is what PATCH /users/:id and the package change write
// through: it never writes is_reseller or parent_user_id, whatever the struct
// carries.
func TestReseller_UserUpdateNeverWritesResellerColumns(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	users := repository.NewUserRepository(gdb)
	rA := seedAccount(t, gdb, "ra", false, true, nil)
	plain := seedAccount(t, gdb, "plain", false, false, nil)
	cA := seedAccount(t, gdb, "ca", false, false, &rA)

	u, err := users.FindByID(ctx, plain)
	require.NoError(t, err)
	u.NameFirst = "Renamed"
	u.IsReseller = true
	u.ParentUserID = &rA
	require.NoError(t, users.Update(ctx, u))
	after, err := users.FindByID(ctx, plain)
	require.NoError(t, err)
	require.Equal(t, "Renamed", after.NameFirst, "the update itself must land")
	require.False(t, after.IsReseller)
	require.Nil(t, after.ParentUserID)

	u, err = users.FindByID(ctx, cA)
	require.NoError(t, err)
	u.NameFirst = "Renamed"
	u.IsReseller = true
	u.ParentUserID = nil
	require.NoError(t, users.Update(ctx, u))
	after, err = users.FindByID(ctx, cA)
	require.NoError(t, err)
	require.Equal(t, "Renamed", after.NameFirst)
	require.False(t, after.IsReseller)
	require.NotNil(t, after.ParentUserID, "a customer must not leave its reseller through Update")
	require.Equal(t, rA, *after.ParentUserID)
}
