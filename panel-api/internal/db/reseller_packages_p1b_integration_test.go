//go:build integration

package db_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/packageops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Reseller packages P1b on MariaDB: the admin update's re-sync, the admin
// scope, and the lifecycle deletes. Trigger refusals are asserted by SQLSTATE
// 45000 and the message constant (requireResellerTriggerError), never by a
// bare require.Error.

// p1bDerived creates a reseller package of r from base through the repository.
func p1bDerived(t *testing.T, gdb *gorm.DB, r string, base *models.HostingPackage, name string, disk, bw uint32) *models.HostingPackage {
	t.Helper()
	got, err := p1aCreator(t, gdb).CreateResellerPackage(context.Background(), r, base.ID, func(b *models.HostingPackage, owner string) (*models.HostingPackage, error) {
		return packageops.Derive(b, owner, packageops.ResellerPackageInput{Name: &name, DiskQuotaMB: &disk, BandwidthQuotaMB: &bw})
	})
	require.NoError(t, err)
	return got
}

func p1bReread(t *testing.T, gdb *gorm.DB, id string) *models.HostingPackage {
	t.Helper()
	var p models.HostingPackage
	require.NoError(t, gdb.First(&p, "id = ?", id).Error)
	return &p
}

// p1bSSHBase is p1aBase with SSH on, so a derived package starts with SSH on.
func p1bSSHBase(t *testing.T, gdb *gorm.DB, name string) *models.HostingPackage {
	t.Helper()
	base := p1aBase(t, gdb, name)
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", base.ID).Update("ssh_enabled", true).Error)
	return p1bReread(t, gdb, base.ID)
}

func TestP1bAdminUpdateResyncsDerivedPackagesAndNothingElse(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	repo := repository.NewPackageRepository(gdb)
	res := repository.NewResellerRepository(gdb)
	r := p1aReseller(t, gdb, "p1b-resync")
	base := p1bSSHBase(t, gdb, "p1b-resync-base")
	other := p1bSSHBase(t, gdb, "p1b-resync-other-base")
	require.NoError(t, res.SetAllowedPackages(ctx, r, []string{base.ID, other.ID}))
	derived := p1bDerived(t, gdb, r, base, "p1b-derived", 50, 80)
	control := p1bDerived(t, gdb, r, other, "p1b-control", 50, 80)
	before := p1bReread(t, gdb, derived.ID)
	controlBefore := p1bReread(t, gdb, control.ID)
	otherBefore := p1bReread(t, gdb, other.ID)
	require.True(t, before.SSHEnabled)
	require.EqualValues(t, 3, before.MaxFTPAccounts)

	// The admin lowers the disk below the derived value, switches SSH off,
	// changes the disabled PHP functions and sets FTP to 0.
	base.DiskQuotaMB = 40
	base.SSHEnabled = false
	fns := "exec,system"
	base.SetPHPDisabledFunctions(&fns)
	base.MaxFTPAccounts = 0
	base.UpdatedAt = time.Now().UTC()
	changes, err := packageops.UpdateAdminPackage(ctx, repo, base)
	require.NoError(t, err)

	require.Len(t, changes, 1)
	require.Equal(t, derived.ID, changes[0].ID)
	require.Equal(t, "p1b-derived", changes[0].Name)
	for _, col := range []string{"disk_quota_mb", "ssh_enabled", "php_disabled_functions", "max_ftp_accounts"} {
		require.Contains(t, changes[0].Columns, col)
	}
	require.NotContains(t, changes[0].Columns, "bandwidth_quota_mb")

	// Re-read from MariaDB: exactly those values changed.
	storedBase := p1bReread(t, gdb, base.ID)
	got := p1bReread(t, gdb, derived.ID)
	want := *before
	want.DiskQuotaMB = 40
	want.SSHEnabled = false
	want.MaxFTPAccounts = 0
	want.PHPDisabledFunctions = storedBase.PHPDisabledFunctions
	want.PHPExecEnabled = storedBase.PHPExecEnabled
	want.UpdatedAt, got.UpdatedAt = time.Time{}, time.Time{}
	require.Equal(t, want, *got)
	require.NotNil(t, got.PHPDisabledFunctions)
	require.Equal(t, "exec,system", *got.PHPDisabledFunctions)
	require.EqualValues(t, 80, got.BandwidthQuotaMB, "the reseller's own lower value stays")
	require.Equal(t, r, *got.OwnerResellerID)
	require.Equal(t, base.ID, *got.BasePackageID)

	// Nothing else moved: the other base and the package derived from it.
	require.Equal(t, *controlBefore, *p1bReread(t, gdb, control.ID))
	require.Equal(t, *otherBefore, *p1bReread(t, gdb, other.ID))

	// Raising the base back leaves the derived values where they are.
	base.DiskQuotaMB = 100
	base.SSHEnabled = true
	base.MaxFTPAccounts = 3
	changes, err = packageops.UpdateAdminPackage(ctx, repo, base)
	require.NoError(t, err)
	require.Empty(t, changes)
	got = p1bReread(t, gdb, derived.ID)
	require.EqualValues(t, 40, got.DiskQuotaMB)
	require.False(t, got.SSHEnabled)
	require.Zero(t, got.MaxFTPAccounts)
}

// A base with derived packages is never written without the re-sync: the
// whole update rolls back.
func TestP1bPlainUpdateRefusesABaseWithDerivedPackages(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	repo := repository.NewPackageRepository(gdb)
	r := p1aReseller(t, gdb, "p1b-plain")
	base := p1bSSHBase(t, gdb, "p1b-plain-base")
	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(ctx, r, []string{base.ID}))
	p1bDerived(t, gdb, r, base, "p1b-plain-derived", 50, 80)

	base.DiskQuotaMB = 10
	require.ErrorIs(t, repo.Update(ctx, base), repository.ErrResyncRequired)
	require.EqualValues(t, 100, p1bReread(t, gdb, base.ID).DiskQuotaMB, "the base write was rolled back")

	// A package with no derived packages still updates the plain way.
	alone := p1aBase(t, gdb, "p1b-plain-alone")
	alone.DiskQuotaMB = 10
	require.NoError(t, repo.Update(ctx, alone))
	require.EqualValues(t, 10, p1bReread(t, gdb, alone.ID).DiskQuotaMB)
}

func TestP1bAdminScopeNeverReturnsOrWritesAResellerPackage(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	repo := repository.NewPackageRepository(gdb)
	r := p1aReseller(t, gdb, "p1b-scope")
	base := p1aBase(t, gdb, "p1b-scope-base")
	admin := p1aBase(t, gdb, "Shared")
	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(ctx, r, []string{base.ID}))
	// The reseller's package shares the admin package's name (unique per owner).
	owned := p1bDerived(t, gdb, r, base, "Shared", 50, 80)

	found, err := repo.FindByName(ctx, "Shared")
	require.NoError(t, err)
	require.Equal(t, admin.ID, found.ID, "FindByName matches the admin package, never the reseller's")
	require.NoError(t, repo.Delete(ctx, admin.ID))
	_, err = repo.FindByName(ctx, "Shared")
	require.ErrorIs(t, err, repository.ErrNotFound, "with the admin package gone the name matches nothing")

	adminRows, adminTotal, err := repo.ListAdmin(ctx, repository.ListOptions{Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, len(adminRows), adminTotal)
	for _, p := range adminRows {
		require.Nil(t, p.OwnerResellerID)
		require.NotEqual(t, owned.ID, p.ID)
	}
	// The shared List still sees it: the server-wide sweeps must reach its users.
	all, total, err := repo.List(ctx, repository.ListOptions{Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, adminTotal+1, total)
	seen := false
	for _, p := range all {
		seen = seen || p.ID == owned.ID
	}
	require.True(t, seen)

	stored := p1bReread(t, gdb, owned.ID)
	stored.DiskQuotaMB = 99999
	require.ErrorIs(t, repo.Update(ctx, stored), repository.ErrResellerPackage)
	_, err = packageops.UpdateAdminPackage(ctx, repo, stored)
	require.ErrorIs(t, err, repository.ErrResellerPackage)
	require.ErrorIs(t, repo.Delete(ctx, owned.ID), repository.ErrResellerPackage)
	require.EqualValues(t, 50, p1bReread(t, gdb, owned.ID).DiskQuotaMB, "still there and unchanged")
}

// An admin lowering the base while a reseller creates a package at the old
// value never ends with a derived package above its base: the create holds
// the base FOR SHARE, the admin update holds it FOR UPDATE and then re-syncs
// every derived row it finds.
func TestP1bConcurrentBaseLowerAndResellerCreateNeverLeaveDerivedAboveBase(t *testing.T) {
	gdb := p2SnapshotDB(t) // snapshot isolation ON, as the production server has it
	ctx := context.Background()
	repo := repository.NewPackageRepository(gdb)
	r := p1aReseller(t, gdb, "p1b-race")
	base := p1aBase(t, gdb, "p1b-race-base")
	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(ctx, r, []string{base.ID}))

	for i := 0; i < 8; i++ {
		// Back to 100 (raising never changes a derived package).
		up := p1bReread(t, gdb, base.ID)
		up.DiskQuotaMB = 100
		_, err := packageops.UpdateAdminPackage(ctx, repo, up)
		require.NoError(t, err)

		creator := p1aCreator(t, gdb)
		low := p1bReread(t, gdb, base.ID)
		low.DiskQuotaMB = 60
		var wg sync.WaitGroup
		var createErr, lowerErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("p1b-race-%d", i)
			disk, bw := uint32(100), uint32(100) // the OLD base value
			_, createErr = creator.CreateResellerPackage(ctx, r, base.ID, func(b *models.HostingPackage, owner string) (*models.HostingPackage, error) {
				return packageops.Derive(b, owner, packageops.ResellerPackageInput{Name: &name, DiskQuotaMB: &disk, BandwidthQuotaMB: &bw})
			})
		}()
		go func() {
			defer wg.Done()
			_, lowerErr = packageops.UpdateAdminPackage(ctx, repo, low)
		}()
		wg.Wait()
		require.NoError(t, lowerErr)
		// The create either ran first (and was then lowered) or saw the new
		// base and was refused as above it. Nothing else is acceptable.
		var above packageops.ErrAboveBase
		if createErr != nil && !errors.As(createErr, &above) {
			t.Fatalf("round %d: unexpected create error: %v", i, createErr)
		}

		stored := p1bReread(t, gdb, base.ID)
		require.EqualValues(t, 60, stored.DiskQuotaMB)
		var derived []models.HostingPackage
		require.NoError(t, gdb.Where("base_package_id = ?", base.ID).Find(&derived).Error)
		for _, d := range derived {
			require.LessOrEqual(t, d.DiskQuotaMB, stored.DiskQuotaMB, "round %d: derived %s is above its base", i, d.Name)
			require.NotZero(t, d.DiskQuotaMB)
		}
	}
}

func p1bOwnedCount(t *testing.T, gdb *gorm.DB, r string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("owner_reseller_id = ?", r).Count(&n).Error)
	return n
}

func p1bIsReseller(t *testing.T, gdb *gorm.DB, id string) bool {
	t.Helper()
	var u models.User
	require.NoError(t, gdb.First(&u, "id = ?", id).Error)
	return u.IsReseller
}

func TestP1bUnmakeAndDeleteDropAResellersOwnPackages(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	res := repository.NewResellerRepository(gdb)
	users := repository.NewUserRepository(gdb)
	base := p1aBase(t, gdb, "p1b-life-base")

	// Unmake with no customers: the packages go with the flag, in one call.
	r1 := p1aReseller(t, gdb, "p1b-unmake")
	require.NoError(t, res.SetAllowedPackages(ctx, r1, []string{base.ID}))
	p1bDerived(t, gdb, r1, base, "p1b-unmake-a", 50, 80)
	p1bDerived(t, gdb, r1, base, "p1b-unmake-b", 60, 80)
	require.NoError(t, res.UnmakeReseller(ctx, r1))
	require.Zero(t, p1bOwnedCount(t, gdb, r1))
	require.False(t, p1bIsReseller(t, gdb, r1))

	// A customer on the reseller's package: refused, and nothing changes.
	r2 := p1aReseller(t, gdb, "p1b-busy")
	require.NoError(t, res.SetAllowedPackages(ctx, r2, []string{base.ID}))
	owned := p1bDerived(t, gdb, r2, base, "p1b-busy-a", 50, 80)
	require.NoError(t, res.SetQuota(ctx, models.ResellerQuota{ResellerID: r2, MaxAccounts: 5, MaxDiskMB: 5000, MaxBandwidthMB: 5000}))
	customer := makeCustomer("p1b-busy-customer", owned.ID)
	require.NoError(t, res.CreateCustomer(ctx, r2, customer))
	require.ErrorIs(t, res.UnmakeReseller(ctx, r2), repository.ErrResellerHasCustomers)
	require.ErrorIs(t, res.DeleteOwnedPackages(ctx, r2), repository.ErrResellerHasCustomers)
	require.EqualValues(t, 1, p1bOwnedCount(t, gdb, r2))
	require.True(t, p1bIsReseller(t, gdb, r2))

	// Detaching that customer is refused by the trigger: it would leave an
	// account without a reseller on that reseller's package.
	require.ErrorIs(t, res.SetParent(ctx, customer.ID, nil), repository.ErrPackageOwnerMismatch)
	err := gdb.Model(&models.User{}).Where("id = ?", customer.ID).Update("parent_user_id", nil).Error
	requireResellerTriggerError(t, err, p1aPackageOwnerMismatchMessage)

	// Deleting a reseller account: the owner foreign key is RESTRICT, so the
	// row cannot go while a package is left; DeleteOwnedPackages first.
	r3 := p1aReseller(t, gdb, "p1b-delete")
	require.NoError(t, res.SetAllowedPackages(ctx, r3, []string{base.ID}))
	p1bDerived(t, gdb, r3, base, "p1b-delete-a", 50, 80)
	var my *mysqldriver.MySQLError
	require.ErrorAs(t, users.Delete(ctx, r3), &my, "RESTRICT keeps the reseller while it owns a package")
	require.Equal(t, uint16(1451), my.Number, "ER_ROW_IS_REFERENCED_2")
	require.True(t, p1bIsReseller(t, gdb, r3), "the reseller row is still there")
	require.NoError(t, res.DeleteOwnedPackages(ctx, r3))
	require.Zero(t, p1bOwnedCount(t, gdb, r3))
	require.True(t, p1bIsReseller(t, gdb, r3), "DeleteOwnedPackages leaves the flag to the account delete")
	require.NoError(t, users.Delete(ctx, r3))
}

// The "in use" backstop. With no customers the users trigger makes an account
// on the reseller's package impossible, so the triggers are dropped here to
// build that state, as P1a's repository-helper test does.
func TestP1bUnmakeRefusedWhileAnOwnPackageIsInUse(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	res := repository.NewResellerRepository(gdb)
	r := p1aReseller(t, gdb, "p1b-inuse")
	base := p1aBase(t, gdb, "p1b-inuse-base")
	require.NoError(t, res.SetAllowedPackages(ctx, r, []string{base.ID}))
	owned := p1bDerived(t, gdb, r, base, "p1b-inuse-a", 50, 80)
	require.NoError(t, gdb.Exec("DROP TRIGGER trg_users_package_owner_insert").Error)
	require.NoError(t, gdb.Exec("DROP TRIGGER trg_users_package_owner_update").Error)
	stray := makeCustomer("p1b-inuse-stray", owned.ID)
	require.NoError(t, repository.NewUserRepository(gdb).Create(ctx, stray))

	var inUse *repository.PackageInUseError
	require.ErrorAs(t, res.UnmakeReseller(ctx, r), &inUse)
	require.EqualValues(t, 1, inUse.Users)
	require.ErrorAs(t, res.DeleteOwnedPackages(ctx, r), &inUse)
	require.EqualValues(t, 1, p1bOwnedCount(t, gdb, r), "the package stays")
	require.True(t, p1bIsReseller(t, gdb, r), "and so does the flag")
}
