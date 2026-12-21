//go:build integration

package db_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/db"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/packageops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Reseller packages P2 on MariaDB: a reseller's own package edits and
// deletes, the totals re-check of a raising edit, and the ownership scope.

// p2SnapshotDB is resellerTestDB with innodb_snapshot_isolation ON on every
// connection (the driver sends an unknown DSN parameter as a session SET), so
// a server that has it OFF by default behaves like one that has it ON. A
// server that refuses the variable fails the test on the first statement.
func p2SnapshotDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := testDSN(t)
	resetSchema(t, dsn)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := db.Open(db.Options{DSN: dsn + sep + "innodb_snapshot_isolation=1", Silent: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, _ := gdb.DB(); sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	var on string
	require.NoError(t, gdb.Raw("SELECT @@innodb_snapshot_isolation").Scan(&on).Error)
	require.Equal(t, "1", on, "innodb_snapshot_isolation must be ON for this test")
	return gdb
}

// p2Reseller makes a reseller that may use base, with the given totals.
func p2Reseller(t *testing.T, gdb *gorm.DB, name string, base *models.HostingPackage, accounts uint32, diskMB, bandwidthMB uint64) string {
	t.Helper()
	ctx := context.Background()
	r := p1aReseller(t, gdb, name)
	repo := repository.NewResellerRepository(gdb)
	require.NoError(t, repo.SetAllowedPackages(ctx, r, []string{base.ID}))
	require.NoError(t, repo.SetQuota(ctx, models.ResellerQuota{ResellerID: r, MaxAccounts: accounts, MaxDiskMB: diskMB, MaxBandwidthMB: bandwidthMB}))
	return r
}

func p2Customer(t *testing.T, gdb *gorm.DB, r, name, pkg string) *models.User {
	t.Helper()
	u := makeCustomer(name, pkg)
	require.NoError(t, repository.NewResellerRepository(gdb).CreateCustomer(context.Background(), r, u))
	return u
}

func p2Edit(t *testing.T, gdb *gorm.DB, r, id string, in packageops.ResellerPackageInput) (*models.HostingPackage, []string, error) {
	t.Helper()
	return repository.NewResellerPackageStore(gdb).UpdateOwned(context.Background(), r, id, packageops.EditOwned(in), packageops.ResellerUpdateColumns())
}

// p2AllocatedDisk is the disk the reseller's customers hold by their packages.
func p2AllocatedDisk(t *testing.T, gdb *gorm.DB, r string) uint64 {
	t.Helper()
	var total uint64
	require.NoError(t, gdb.Raw("SELECT COALESCE(SUM(p.disk_quota_mb),0) FROM users c JOIN hosting_packages p ON p.id = c.package_id WHERE c.parent_user_id = ?", r).Scan(&total).Error)
	return total
}

// 1. A raise is refused when the customers on every package would then hold
// more than the quota, and accepted when they fit. Disk and bandwidth.
func TestP2RaiseIsCheckedAgainstTheResellersTotals(t *testing.T) {
	gdb := resellerTestDB(t)
	base := p1aBase(t, gdb, "p2-raise-base") // disk 100, bandwidth 200
	r := p2Reseller(t, gdb, "p2-raise", base, 10, 150, 300)
	pkg := p1bDerived(t, gdb, r, base, "p2-raise-pkg", 50, 100)
	p2Customer(t, gdb, r, "p2-raise-c1", pkg.ID)
	p2Customer(t, gdb, r, "p2-raise-c2", pkg.ID)

	before := p1bReread(t, gdb, pkg.ID)
	_, _, err := p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(76)}) // 2 x 76 = 152 > 150
	require.ErrorIs(t, err, repository.ErrQuotaDisk)
	require.Equal(t, before, p1bReread(t, gdb, pkg.ID), "a refused raise is rolled back whole")

	out, cols, err := p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(75)}) // 150 fits
	require.NoError(t, err)
	require.Equal(t, []string{"disk_quota_mb"}, cols)
	require.EqualValues(t, 75, out.DiskQuotaMB)
	require.EqualValues(t, 75, p1bReread(t, gdb, pkg.ID).DiskQuotaMB)

	before = p1bReread(t, gdb, pkg.ID)
	_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{BandwidthQuotaMB: u32p(151)}) // 302 > 300
	require.ErrorIs(t, err, repository.ErrQuotaBandwidth)
	require.Equal(t, before, p1bReread(t, gdb, pkg.ID))

	_, cols, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{BandwidthQuotaMB: u32p(150)})
	require.NoError(t, err)
	require.Equal(t, []string{"bandwidth_quota_mb"}, cols)
	require.EqualValues(t, 150, p1bReread(t, gdb, pkg.ID).BandwidthQuotaMB)

	// No quota row at all: a raise is refused, a lowering edit is not.
	require.NoError(t, gdb.Exec("DELETE FROM reseller_quotas WHERE reseller_id = ?", r).Error)
	_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(76)})
	require.ErrorIs(t, err, repository.ErrQuotaDisk)
	_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(74)})
	require.NoError(t, err)
}

// 2. A reseller already over its quota (the admin lowered it) can still
// lower a package, and rename it; it cannot raise one.
func TestP2LoweringEditIsAcceptedWhenTheResellerIsOverItsQuota(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	base := p1aBase(t, gdb, "p2-over-base")
	r := p2Reseller(t, gdb, "p2-over", base, 10, 150, 300)
	pkg := p1bDerived(t, gdb, r, base, "p2-over-pkg", 50, 100)
	p2Customer(t, gdb, r, "p2-over-c1", pkg.ID)
	p2Customer(t, gdb, r, "p2-over-c2", pkg.ID)
	require.NoError(t, repository.NewResellerRepository(gdb).SetQuota(ctx, models.ResellerQuota{ResellerID: r, MaxAccounts: 10, MaxDiskMB: 10, MaxBandwidthMB: 10}))

	renamed := "p2-over-renamed"
	_, cols, err := p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{Name: &renamed, DiskQuotaMB: u32p(40), BandwidthQuotaMB: u32p(90)})
	require.NoError(t, err)
	require.Equal(t, []string{"bandwidth_quota_mb", "disk_quota_mb", "name"}, cols)
	got := p1bReread(t, gdb, pkg.ID)
	require.EqualValues(t, 40, got.DiskQuotaMB)
	require.EqualValues(t, 90, got.BandwidthQuotaMB)
	require.Equal(t, renamed, got.Name)

	// Lower disk and raise bandwidth in one edit: only the raised one is checked.
	_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(30), BandwidthQuotaMB: u32p(91)})
	require.ErrorIs(t, err, repository.ErrQuotaBandwidth)
	_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(41)})
	require.ErrorIs(t, err, repository.ErrQuotaDisk)
	require.EqualValues(t, 40, p1bReread(t, gdb, pkg.ID).DiskQuotaMB)
}

// 3. Two edits that each raise a different package and a customer moved onto
// one of them, all at once: the reseller's customers never end up holding
// more disk than its quota. Each of the three alone fits; no two raises fit
// together, and a raise of A does not fit with the move onto A.
func TestP2ConcurrentRaisesAndACustomerMoveNeverExceedTheQuota(t *testing.T) {
	gdb := p2SnapshotDB(t)
	ctx := context.Background()
	base := p1aBase(t, gdb, "p2-race-base")
	const quota = 60
	r := p2Reseller(t, gdb, "p2-race", base, 10, quota, 100000)
	a := p1bDerived(t, gdb, r, base, "p2-race-a", 10, 10)
	b := p1bDerived(t, gdb, r, base, "p2-race-b", 10, 10)
	c := p1bDerived(t, gdb, r, base, "p2-race-c", 10, 10)
	p2Customer(t, gdb, r, "p2-race-c1", a.ID)
	p2Customer(t, gdb, r, "p2-race-c2", b.ID)
	mover := p2Customer(t, gdb, r, "p2-race-c3", c.ID)
	resellers := repository.NewResellerRepository(gdb)

	for i := 0; i < 8; i++ {
		// Back to 10 + 10 + 10. Lowering is never refused.
		for _, id := range []string{a.ID, b.ID} {
			_, _, err := p2Edit(t, gdb, r, id, packageops.ResellerPackageInput{DiskQuotaMB: u32p(10)})
			require.NoError(t, err)
		}
		require.NoError(t, resellers.SetCustomerPackage(ctx, mover.ID, &c.ID))
		require.EqualValues(t, 30, p2AllocatedDisk(t, gdb, r))

		var wg sync.WaitGroup
		errs := make([]error, 3)
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, _, errs[0] = p2Edit(t, gdb, r, a.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(40)})
		}()
		go func() {
			defer wg.Done()
			_, _, errs[1] = p2Edit(t, gdb, r, b.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(40)})
		}()
		go func() {
			defer wg.Done()
			errs[2] = resellers.SetCustomerPackage(ctx, mover.ID, &a.ID)
		}()
		wg.Wait()
		won := 0
		for n, err := range errs {
			if err == nil {
				won++
				continue
			}
			if !errors.Is(err, repository.ErrQuotaDisk) {
				t.Fatalf("round %d: writer %d: unexpected error: %v", i, n, err)
			}
		}
		require.NotZero(t, won, "round %d: each write alone fits, so the first one to run is accepted", i)
		require.LessOrEqual(t, p2AllocatedDisk(t, gdb, r), uint64(quota), "round %d: the customers hold more disk than the quota", i)
	}
}

// 4. A reseller raising its package to the base's old value while the admin
// lowers the base never ends with the package above its base.
func TestP2ConcurrentBaseLowerAndResellerRaiseNeverLeaveThePackageAboveItsBase(t *testing.T) {
	gdb := p2SnapshotDB(t)
	ctx := context.Background()
	admin := repository.NewPackageRepository(gdb)
	base := p1aBase(t, gdb, "p2-lower-base")
	r := p2Reseller(t, gdb, "p2-lower", base, 10, 100000, 100000)
	pkg := p1bDerived(t, gdb, r, base, "p2-lower-pkg", 50, 50)

	for i := 0; i < 8; i++ {
		up := p1bReread(t, gdb, base.ID)
		up.DiskQuotaMB = 100
		_, err := packageops.UpdateAdminPackage(ctx, admin, up)
		require.NoError(t, err)
		_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(50)})
		require.NoError(t, err)

		low := p1bReread(t, gdb, base.ID)
		low.DiskQuotaMB = 60
		var wg sync.WaitGroup
		var editErr, lowerErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, editErr = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(100)}) // the OLD base value
		}()
		go func() {
			defer wg.Done()
			_, lowerErr = packageops.UpdateAdminPackage(ctx, admin, low)
		}()
		wg.Wait()
		require.NoError(t, lowerErr)
		// The edit either ran first (and was then lowered with the base) or
		// saw the new base and was refused as above it.
		var above packageops.ErrAboveBase
		if editErr != nil && !errors.As(editErr, &above) {
			t.Fatalf("round %d: unexpected edit error: %v", i, editErr)
		}
		storedBase := p1bReread(t, gdb, base.ID)
		require.EqualValues(t, 60, storedBase.DiskQuotaMB)
		got := p1bReread(t, gdb, pkg.ID)
		require.LessOrEqual(t, got.DiskQuotaMB, storedBase.DiskQuotaMB, "round %d: the package is above its base", i)
		require.NotZero(t, got.DiskQuotaMB)
	}
}

// 5. Another reseller's package and an admin package are not found, by every
// method, and are left as they were.
func TestP2AnotherResellersPackageAndAnAdminPackageAreNotFound(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	base := p1aBase(t, gdb, "p2-scope-base")
	a := p2Reseller(t, gdb, "p2-scope-a", base, 10, 1000, 1000)
	b := p2Reseller(t, gdb, "p2-scope-b", base, 10, 1000, 1000)
	theirs := p1bDerived(t, gdb, b, base, "p2-scope-theirs", 50, 50)
	store := repository.NewResellerPackageStore(gdb)
	beforeTheirs, beforeBase := p1bReread(t, gdb, theirs.ID), p1bReread(t, gdb, base.ID)

	renamed := "p2-scope-taken"
	for _, id := range []string{theirs.ID, base.ID, "01JZ0000000000000000000001"} {
		_, err := store.GetOwned(ctx, a, id)
		require.ErrorIs(t, err, repository.ErrNotFound, id)
		_, _, err = p2Edit(t, gdb, a, id, packageops.ResellerPackageInput{Name: &renamed, DiskQuotaMB: u32p(1)})
		require.ErrorIs(t, err, repository.ErrNotFound, id)
		_, err = store.DeleteOwned(ctx, a, id)
		require.ErrorIs(t, err, repository.ErrNotFound, id)
	}
	require.Equal(t, beforeTheirs, p1bReread(t, gdb, theirs.ID))
	require.Equal(t, beforeBase, p1bReread(t, gdb, base.ID))

	list, err := store.ListOwned(ctx, a)
	require.NoError(t, err)
	require.Empty(t, list)
}

// 6. A package with an account on it is not deleted; once the account has
// moved to another package it is.
func TestP2DeleteIsRefusedWhileAnAccountIsOnThePackage(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	base := p1aBase(t, gdb, "p2-del-base")
	r := p2Reseller(t, gdb, "p2-del", base, 10, 1000, 1000)
	pkg := p1bDerived(t, gdb, r, base, "p2-del-pkg", 50, 50)
	customer := p2Customer(t, gdb, r, "p2-del-c1", pkg.ID)
	store := repository.NewResellerPackageStore(gdb)

	_, err := store.DeleteOwned(ctx, r, pkg.ID)
	var inUse *repository.PackageInUseError
	require.ErrorAs(t, err, &inUse)
	require.EqualValues(t, 1, inUse.Users)
	require.Equal(t, pkg.ID, p1bReread(t, gdb, pkg.ID).ID, "the row stays")

	require.NoError(t, repository.NewResellerRepository(gdb).SetCustomerPackage(ctx, customer.ID, &base.ID))
	deleted, err := store.DeleteOwned(ctx, r, pkg.ID)
	require.NoError(t, err)
	require.Equal(t, "p2-del-pkg", deleted.Name)
	var left int64
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", pkg.ID).Count(&left).Error)
	require.Zero(t, left)
	_, err = store.DeleteOwned(ctx, r, pkg.ID)
	require.ErrorIs(t, err, repository.ErrNotFound)
}

// 7. A suspended reseller creates, edits and deletes nothing.
func TestP2SuspendedResellerWritesNothing(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	base := p1aBase(t, gdb, "p2-susp-base")
	r := p2Reseller(t, gdb, "p2-susp", base, 10, 1000, 1000)
	pkg := p1bDerived(t, gdb, r, base, "p2-susp-pkg", 50, 50)
	require.NoError(t, repository.NewUserRepository(gdb).SetSuspended(ctx, r, true, "unpaid"))
	store := repository.NewResellerPackageStore(gdb)
	before := p1bReread(t, gdb, pkg.ID)

	name := "p2-susp-new"
	_, err := store.CreateResellerPackage(ctx, r, base.ID, func(b *models.HostingPackage, owner string) (*models.HostingPackage, error) {
		return packageops.Derive(b, owner, packageops.ResellerPackageInput{Name: &name})
	})
	require.ErrorIs(t, err, repository.ErrResellerSuspended)
	_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(10)})
	require.ErrorIs(t, err, repository.ErrResellerSuspended)
	_, err = store.DeleteOwned(ctx, r, pkg.ID)
	require.ErrorIs(t, err, repository.ErrResellerSuspended)

	require.EqualValues(t, 1, p1bOwnedCount(t, gdb, r))
	require.Equal(t, before, p1bReread(t, gdb, pkg.ID))

	// The reads still answer: the handler is what refuses a suspended reseller there.
	require.NoError(t, repository.NewUserRepository(gdb).SetSuspended(ctx, r, false, ""))
	_, _, err = p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{DiskQuotaMB: u32p(10)})
	require.NoError(t, err)
}

// 8. A name is unique within one reseller only.
func TestP2PackageNamesAreUniquePerReseller(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	base := p1aBase(t, gdb, "p2-name-shared")
	a := p2Reseller(t, gdb, "p2-name-a", base, 10, 1000, 1000)
	b := p2Reseller(t, gdb, "p2-name-b", base, 10, 1000, 1000)
	store := repository.NewResellerPackageStore(gdb)
	create := func(r, name string) (*models.HostingPackage, error) {
		return store.CreateResellerPackage(ctx, r, base.ID, func(bp *models.HostingPackage, owner string) (*models.HostingPackage, error) {
			return packageops.Derive(bp, owner, packageops.ResellerPackageInput{Name: &name})
		})
	}
	first, err := create(a, "p2-name-one")
	require.NoError(t, err)
	_, err = create(a, "p2-name-one")
	require.ErrorIs(t, err, repository.ErrConflict, "a duplicate within one reseller")
	second, err := create(a, "p2-name-two")
	require.NoError(t, err)
	dup := "p2-name-one"
	_, _, err = p2Edit(t, gdb, a, second.ID, packageops.ResellerPackageInput{Name: &dup})
	require.ErrorIs(t, err, repository.ErrConflict, "a rename onto its own other package")
	require.Equal(t, "p2-name-two", p1bReread(t, gdb, second.ID).Name)

	_, err = create(b, "p2-name-one")
	require.NoError(t, err, "another reseller may use the same name")
	_, err = create(a, "p2-name-shared")
	require.NoError(t, err, "the same name as an admin package")
	shared := "p2-name-shared"
	_, _, err = p2Edit(t, gdb, b, p1bDerived(t, gdb, b, base, "p2-name-tmp", 50, 50).ID, packageops.ResellerPackageInput{Name: &shared})
	require.NoError(t, err)
	require.Equal(t, "p2-name-one", p1bReread(t, gdb, first.ID).Name)
}

// 9. Values lowered to zero reach the row: SSH off, Git deploy off, FTP 0.
func TestP2ZeroValuesPersist(t *testing.T) {
	gdb := resellerTestDB(t)
	base := p1bSSHBase(t, gdb, "p2-zero-base")
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", base.ID).Update("git_deploy_enabled", true).Error)
	base = p1bReread(t, gdb, base.ID)
	r := p2Reseller(t, gdb, "p2-zero", base, 10, 1000, 1000)
	pkg := p1bDerived(t, gdb, r, base, "p2-zero-pkg", 50, 50)
	start := p1bReread(t, gdb, pkg.ID)
	require.True(t, start.SSHEnabled)
	require.True(t, start.GitDeployEnabled)
	require.EqualValues(t, 3, start.MaxFTPAccounts)

	off := false
	out, cols, err := p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{SSHEnabled: &off, GitDeployEnabled: &off, MaxFTPAccounts: u32p(0)})
	require.NoError(t, err)
	require.Equal(t, []string{"git_deploy_enabled", "max_ftp_accounts", "ssh_enabled"}, cols)
	require.False(t, out.SSHEnabled)
	got := p1bReread(t, gdb, pkg.ID)
	require.False(t, got.SSHEnabled)
	require.False(t, got.GitDeployEnabled)
	require.Zero(t, got.MaxFTPAccounts)
	require.EqualValues(t, 50, got.DiskQuotaMB, "nothing else changed")
	require.Equal(t, start.Name, got.Name)

	// An edit that changes nothing writes nothing.
	same, cols, err := p2Edit(t, gdb, r, pkg.ID, packageops.ResellerPackageInput{SSHEnabled: &off})
	require.NoError(t, err)
	require.Empty(t, cols)
	require.Equal(t, got.UpdatedAt, same.UpdatedAt)
}

// 10. ListOwned returns the caller's packages only, by name, each with its
// base's name and the number of accounts on it.
func TestP2ListOwnedHasBaseNamesAndCustomerCounts(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	base1 := p1aBase(t, gdb, "p2-list-tier1")
	base2 := p1aBase(t, gdb, "p2-list-tier2")
	a := p2Reseller(t, gdb, "p2-list-a", base1, 10, 1000, 1000)
	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(ctx, a, []string{base1.ID, base2.ID}))
	b := p2Reseller(t, gdb, "p2-list-b", base1, 10, 1000, 1000)
	zeta := p1bDerived(t, gdb, a, base1, "p2-list-zeta", 50, 50)
	alpha := p1bDerived(t, gdb, a, base2, "p2-list-alpha", 50, 50)
	p1bDerived(t, gdb, b, base1, "p2-list-theirs", 50, 50)
	for i := 0; i < 2; i++ {
		p2Customer(t, gdb, a, fmt.Sprintf("p2-list-c%d", i), zeta.ID)
	}
	store := repository.NewResellerPackageStore(gdb)

	list, err := store.ListOwned(ctx, a)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, alpha.ID, list[0].Package.ID)
	require.Equal(t, "p2-list-tier2", list[0].BaseName)
	require.Zero(t, list[0].Customers)
	require.Equal(t, zeta.ID, list[1].Package.ID)
	require.Equal(t, "p2-list-tier1", list[1].BaseName)
	require.EqualValues(t, 2, list[1].Customers)
	require.Equal(t, *p1bReread(t, gdb, zeta.ID), list[1].Package)

	one, err := store.GetOwned(ctx, a, zeta.ID)
	require.NoError(t, err)
	require.Equal(t, list[1], *one)
}
