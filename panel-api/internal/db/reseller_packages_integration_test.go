//go:build integration

package db_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/packageops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	p1aPackageOwnerMismatchMessage     = "package owner does not match user parent"
	p1aResellerPackageImmutableMessage = "reseller package ownership is immutable"
)

func requireResellerTriggerError(t *testing.T, err error, message string) {
	t.Helper()
	var mysqlErr *mysql.MySQLError
	require.ErrorAs(t, err, &mysqlErr)
	require.Equal(t, "45000", string(mysqlErr.SQLState[:]))
	require.Equal(t, message, mysqlErr.Message)
}

func p1aBase(t *testing.T, gdb *gorm.DB, name string) *models.HostingPackage {
	t.Helper()
	p := &models.HostingPackage{ID: ids.NewULID(), Name: name, DiskQuotaMB: 100, BandwidthQuotaMB: 200, MaxDomains: 10, MaxEmailAccounts: 10, MaxDatabases: 10, MaxDatabaseUsers: 10, MaxFTPAccounts: 3, MaxBackupSchedules: 0, PHPDisabledFunctions: nil, NspawnImageVersion: nil, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	require.NoError(t, gdb.Select("*").Create(p).Error)
	return p
}
func p1aReseller(t *testing.T, gdb *gorm.DB, name string) string {
	return seedAccount(t, gdb, name, false, true, nil)
}
func p1aDerive(ctx context.Context, base *models.HostingPackage, reseller string) (*models.HostingPackage, error) {
	return packageops.Derive(base, reseller, packageops.ResellerPackageInput{Name: p1aName("derived-" + reseller[:8])})
}
func p1aName(v string) *string { return &v }
func p1aCreator(t *testing.T, gdb *gorm.DB) repository.ResellerPackageCreator {
	t.Helper()
	c, ok := repository.NewPackageRepository(gdb).(repository.ResellerPackageCreator)
	require.True(t, ok)
	return c
}

func TestResellerPackagesTriggersAndTypedMismatch(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	rA := p1aReseller(t, gdb, "p1ar-a")
	rB := p1aReseller(t, gdb, "p1ar-b")
	base := p1aBase(t, gdb, "p1a-base")
	name := "derived-a"
	derived, err := packageops.Derive(base, rA, packageops.ResellerPackageInput{Name: &name})
	require.NoError(t, err)
	require.NoError(t, gdb.Select("*").Create(derived).Error)
	// Direct SQL-equivalent GORM writes exercise the DB trigger rather than userops guards.
	outsider := seedAccount(t, gdb, "p1a-outsider", false, false, nil)
	err = gdb.Model(&models.User{}).Where("id = ?", outsider).Update("package_id", derived.ID).Error
	requireResellerTriggerError(t, err, p1aPackageOwnerMismatchMessage)
	customer := seedAccount(t, gdb, "p1a-customer", false, false, nil)
	require.NoError(t, gdb.Model(&models.User{}).Where("id = ?", customer).Updates(map[string]any{"package_id": derived.ID, "parent_user_id": rA}).Error)
	err = gdb.Model(&models.User{}).Where("id = ?", customer).Update("parent_user_id", rB).Error
	requireResellerTriggerError(t, err, p1aPackageOwnerMismatchMessage)
	err = gdb.Model(&models.User{}).Where("id = ?", customer).Update("parent_user_id", nil).Error
	requireResellerTriggerError(t, err, p1aPackageOwnerMismatchMessage)
	err = gdb.Model(&models.User{}).Where("id = ?", rA).Update("package_id", derived.ID).Error
	requireResellerTriggerError(t, err, p1aPackageOwnerMismatchMessage)
	typed := makeCustomer("p1a-typed", base.ID)
	err = repository.NewUserRepository(gdb).Create(ctx, typed)
	require.NoError(t, err)
	// Update writes only the profile columns, so a changed PackageID is ignored.
	typed.PackageID = &derived.ID
	require.NoError(t, repository.NewUserRepository(gdb).Update(ctx, typed))
	var stored models.User
	require.NoError(t, gdb.First(&stored, "id = ?", typed.ID).Error)
	require.NotNil(t, stored.PackageID)
	require.Equal(t, base.ID, *stored.PackageID)
	// SetPackageID is the package writer and surfaces the trigger refusal.
	err = repository.NewUserRepository(gdb).SetPackageID(ctx, typed.ID, &derived.ID)
	require.ErrorIs(t, err, repository.ErrPackageOwnerMismatch)
	// Owner/base immutable and derived-of-derived base guard.
	err = gdb.Model(&models.HostingPackage{}).Where("id = ?", derived.ID).Update("owner_reseller_id", rB).Error
	requireResellerTriggerError(t, err, p1aResellerPackageImmutableMessage)
	err = gdb.Model(&models.HostingPackage{}).Where("id = ?", derived.ID).Update("base_package_id", derived.ID).Error
	requireResellerTriggerError(t, err, p1aResellerPackageImmutableMessage)
	chain := *derived
	chain.ID = ids.NewULID()
	chain.Name = "p1a-chain"
	chain.BasePackageID = &derived.ID
	err = repository.NewPackageRepository(gdb).Create(ctx, &chain)
	require.ErrorIs(t, err, repository.ErrBaseNotAdminPackage)
}

func TestResellerPackagesOwnerKeyAndScopedNames(t *testing.T) {
	gdb := resellerTestDB(t)
	reseller := p1aReseller(t, gdb, "p1a-owner-key")
	base := p1aBase(t, gdb, "p1a-owner-key-base")

	// The trigger owns the namespace key even when a raw insert supplies a value.
	err := gdb.Exec(`INSERT INTO hosting_packages (id, name, owner_key, created_at, updated_at) VALUES (?, ?, 'x', NOW(6), NOW(6))`, ids.NewULID(), "p1a-owner-key-raw").Error
	require.NoError(t, err)
	var ownerKey string
	require.NoError(t, gdb.Raw(`SELECT owner_key FROM hosting_packages WHERE name = ?`, "p1a-owner-key-raw").Scan(&ownerKey).Error)
	require.Equal(t, "", ownerKey)

	admin := p1aBase(t, gdb, "p1a-owner-key-shared")
	duplicate := *admin
	duplicate.ID = ids.NewULID()
	err = gdb.Select("*").Create(&duplicate).Error
	var mysqlErr *mysql.MySQLError
	require.ErrorAs(t, err, &mysqlErr)
	require.Equal(t, uint16(1062), mysqlErr.Number)

	sharedName := admin.Name
	derived, err := packageops.Derive(base, reseller, packageops.ResellerPackageInput{Name: &sharedName})
	require.NoError(t, err)
	require.NoError(t, gdb.Select("*").Create(derived).Error)

	err = gdb.Exec(`UPDATE hosting_packages SET owner_key = 'x' WHERE id = ?`, base.ID).Error
	requireResellerTriggerError(t, err, p1aResellerPackageImmutableMessage)
}

func TestResellerPackagesCopiedRoundTripAndResync(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	r := p1aReseller(t, gdb, "p1a-roundtrip")
	base := p1aBase(t, gdb, "p1a-roundtrip-base")
	base.CPUQuotaPercent = 0
	base.MemoryLimitMB = 0
	base.IOReadMbps = 0
	base.IOWriteMbps = 0
	base.MaxTasks = 0
	base.MaxDockerApps = 0
	base.MaxPythonApps = 0
	base.DockerAppSlugs = ""
	base.MaxBackups = 0
	base.ScheduledBackupsEnabled = false
	base.MaxBackupSchedules = 0
	base.FpmMaxChildrenCap = 0
	base.FpmWorkerMemMb = 0
	base.AllowedBackupDestinationKinds = ""
	base.BackupRetentionPolicy = ""
	base.CGIEnabled = false
	base.WebmailEnabled = false
	base.PHPExecEnabled = false
	base.WebsiteSendsEmail = false
	base.ComposerEnabled = false
	base.GitDeployEnabled = false
	base.WebmailBrandingEnabled = false
	base.RedisKeysPerCall = 0
	base.EgressSSHOut = false
	base.EgressSSHOutCIDRs = ""
	base.EgressICMP = false
	base.FpmUserCanEdit = false
	base.FpmAdvancedMode = false
	base.FpmVersionDefaults = ""
	base.FpmSiteMaxChildren = 0
	base.PHPSettingsPolicy = ""
	base.PHPDisabledFunctions = nil
	base.NspawnImageVersion = nil
	require.NoError(t, gdb.Model(base).Select("*").Updates(base).Error)
	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(ctx, r, []string{base.ID}))
	inName := "p1a-roundtrip-derived"
	in := packageops.ResellerPackageInput{Name: &inName, DiskQuotaMB: u32p(50), BandwidthQuotaMB: u32p(80)}
	got, err := p1aCreator(t, gdb).CreateResellerPackage(ctx, r, base.ID, func(b *models.HostingPackage, owner string) (*models.HostingPackage, error) {
		return packageops.Derive(b, owner, in)
	})
	require.NoError(t, err)
	var reread models.HostingPackage
	require.NoError(t, gdb.First(&reread, "id = ?", got.ID).Error)
	require.False(t, reread.CreatedAt.IsZero(), "derived package retains its insert creation time")
	for field, class := range packageops.ResellerFieldClasses {
		if class == packageops.Copied {
			require.True(t, reflect.DeepEqual(p1aField(base, field), p1aField(&reread, field)), "copied field %s differs: base=%#v derived=%#v", field, p1aField(base, field), p1aField(&reread, field))
		}
	}
	// Enable SSH on the admin base, then make the derived row true so the
	// following base change proves Resync writes an explicit false value.
	base.SSHEnabled = true
	require.NoError(t, gdb.Model(base).Update("ssh_enabled", true).Error)
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", reread.ID).Update("ssh_enabled", true).Error)
	reread.SSHEnabled = true
	base.PHPSettingsPolicy = "new-policy"
	base.PHPDisabledFunctions = p1aName("exec")
	base.NspawnImageVersion = p1aName("bookworm")
	base.SSHEnabled = false
	base.MaxFTPAccounts = 0
	base.MaxBackupSchedules = 0
	require.NoError(t, gdb.Model(base).Select("*").Updates(base).Error)
	synced, changed := packageops.Resync(base, &reread)
	require.Contains(t, changed, "ssh_enabled")
	require.Contains(t, changed, "max_ftp_accounts")
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", got.ID).Select(packageops.ResellerUpdateColumns()).Updates(synced).Error)
	require.NoError(t, gdb.First(&reread, "id = ?", got.ID).Error)
	for field, class := range packageops.ResellerFieldClasses {
		if class == packageops.Copied {
			require.True(t, reflect.DeepEqual(p1aField(base, field), p1aField(&reread, field)), "resynced copied field %s differs", field)
		}
	}
	require.False(t, reread.SSHEnabled)
	require.Zero(t, reread.MaxFTPAccounts)
	require.Zero(t, reread.MaxBackupSchedules)
}
func p1aField(p *models.HostingPackage, n string) any {
	return reflect.ValueOf(p).Elem().FieldByName(n).Interface()
}
func u32p(v uint32) *uint32 { return &v }

func TestResellerPackagesBaseAllowanceAndLifecycle(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	r := p1aReseller(t, gdb, "p1a-life")
	other := p1aReseller(t, gdb, "p1a-life-other")
	base := p1aBase(t, gdb, "p1a-life-base")
	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(ctx, r, []string{base.ID}))
	name := "owned"
	owned, err := packageops.Derive(base, r, packageops.ResellerPackageInput{Name: &name, DiskQuotaMB: u32p(50), BandwidthQuotaMB: u32p(50)})
	require.NoError(t, err)
	require.NoError(t, gdb.Select("*").Create(owned).Error)
	_, err = packageops.Derive(owned, r, packageops.ResellerPackageInput{Name: &name})
	require.ErrorIs(t, err, packageops.ErrBaseNotAdminPackage)
	foreignName := "foreign"
	foreign, err := packageops.Derive(base, other, packageops.ResellerPackageInput{Name: &foreignName, DiskQuotaMB: u32p(50), BandwidthQuotaMB: u32p(50)})
	require.NoError(t, err)
	require.NoError(t, gdb.Select("*").Create(foreign).Error)
	_, err = packageops.Derive(foreign, r, packageops.ResellerPackageInput{Name: &name})
	require.ErrorIs(t, err, packageops.ErrBaseNotAdminPackage)
	_, err = p1aCreator(t, gdb).CreateResellerPackage(ctx, r, owned.ID, func(b *models.HostingPackage, o string) (*models.HostingPackage, error) {
		return packageops.Derive(b, o, packageops.ResellerPackageInput{Name: &name})
	})
	require.ErrorIs(t, err, repository.ErrBaseNotAdminPackage)
	_, err = p1aCreator(t, gdb).CreateResellerPackage(ctx, r, foreign.ID, func(b *models.HostingPackage, o string) (*models.HostingPackage, error) {
		return packageops.Derive(b, o, packageops.ResellerPackageInput{Name: &name})
	})
	require.ErrorIs(t, err, repository.ErrBaseNotAdminPackage)
	res := repository.NewResellerRepository(gdb)
	require.ErrorIs(t, res.SetAllowedPackages(ctx, r, []string{owned.ID}), repository.ErrPackageIsResellerOwned)
	require.Error(t, res.SetAllowedPackages(ctx, r, nil))
	var baseHasDerived *repository.ErrBaseHasDerived
	err = res.SetAllowedPackages(ctx, r, nil)
	require.ErrorAs(t, err, &baseHasDerived)
	require.Contains(t, baseHasDerived.Names, owned.Name)
	var hasDerived *repository.PackageHasDerivedError
	err = repository.NewPackageRepository(gdb).Delete(ctx, base.ID)
	require.ErrorAs(t, err, &hasDerived)
	require.Contains(t, hasDerived.Names, owned.Name)
}

func TestResellerPackagesUnlimitedAndFiniteResyncBoundaries(t *testing.T) {
	b := &models.HostingPackage{ID: "base", Name: "base", DiskQuotaMB: 0, BandwidthQuotaMB: 0, MaxDomains: 0}
	d := &models.HostingPackage{ID: "derived", Name: "derived", DiskQuotaMB: 80, BandwidthQuotaMB: 70, MaxDomains: 0}
	n := "x"
	_, err := packageops.Derive(b, "r", packageops.ResellerPackageInput{Name: &n})
	var nf packageops.ErrNotFinite
	require.ErrorAs(t, err, &nf)
	require.Equal(t, "DiskQuotaMB", nf.Field)
	b.MaxDomains = 9
	synced, _ := packageops.Resync(b, d)
	require.EqualValues(t, 9, synced.MaxDomains)
	b.MaxDomains = 0
	d.MaxDomains = 4
	synced, _ = packageops.Resync(b, d)
	require.EqualValues(t, 4, synced.MaxDomains)
	b.DiskQuotaMB = 0
	synced, _ = packageops.Resync(b, d)
	require.EqualValues(t, 80, synced.DiskQuotaMB)
}

func TestResellerPackagesConcurrentCreateCapsAtTwenty(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	r := p1aReseller(t, gdb, "p1a-cap")
	base := p1aBase(t, gdb, "p1a-cap-base")
	require.NoError(t, repository.NewResellerRepository(gdb).SetAllowedPackages(ctx, r, []string{base.ID}))
	creator := p1aCreator(t, gdb)
	for i := 0; i < 19; i++ {
		n := fmt.Sprintf("p1a-existing-%02d", i)
		_, err := creator.CreateResellerPackage(ctx, r, base.ID, func(b *models.HostingPackage, o string) (*models.HostingPackage, error) {
			return packageops.Derive(b, o, packageops.ResellerPackageInput{Name: &n, DiskQuotaMB: u32p(50), BandwidthQuotaMB: u32p(50)})
		})
		require.NoError(t, err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n := fmt.Sprintf("p1a-race-%d", i)
			_, e := creator.CreateResellerPackage(ctx, r, base.ID, func(b *models.HostingPackage, o string) (*models.HostingPackage, error) {
				return packageops.Derive(b, o, packageops.ResellerPackageInput{Name: &n, DiskQuotaMB: u32p(50), BandwidthQuotaMB: u32p(50)})
			})
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	success, limit := 0, 0
	for e := range errs {
		if e == nil {
			success++
		} else if errors.Is(e, repository.ErrResellerPackageLimit) {
			limit++
		} else {
			t.Errorf("unexpected create error: %v", e)
		}
	}
	require.Equal(t, 1, success)
	require.Equal(t, 1, limit)
}

func TestResellerPackagesOwnAllowedAndOtherResellerRejectedOnAllCustomerPaths(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	r := p1aReseller(t, gdb, "p1a-path-r")
	other := p1aReseller(t, gdb, "p1a-path-other")
	base := p1aBase(t, gdb, "p1a-path-base")
	repo := repository.NewResellerRepository(gdb)
	require.NoError(t, repo.SetAllowedPackages(ctx, r, []string{base.ID}))
	own := p1aOwnedRow(t, gdb, r, base.ID, "p1a-own")
	foreign := p1aOwnedRow(t, gdb, other, base.ID, "p1a-foreign")
	require.NoError(t, repo.SetQuota(ctx, models.ResellerQuota{ResellerID: r, MaxAccounts: 10, MaxDiskMB: 5000, MaxBandwidthMB: 5000}))
	u := makeCustomer("p1a-create-own", own.ID)
	require.NoError(t, repo.CreateCustomer(ctx, r, u))
	bad := makeCustomer("p1a-create-foreign", foreign.ID)
	require.ErrorIs(t, repo.CreateCustomer(ctx, r, bad), repository.ErrPackageNotAllowed)
	attached := makeCustomer("p1a-attach-own", own.ID)
	require.ErrorIs(t, repository.NewUserRepository(gdb).Create(ctx, attached), repository.ErrPackageOwnerMismatch)
	attached = makeCustomer("p1a-attach-base", base.ID)
	require.NoError(t, repository.NewUserRepository(gdb).Create(ctx, attached))
	require.NoError(t, repo.AttachCustomer(ctx, r, attached.ID))
	// The DB trigger prevents this inconsistent unparented row in normal operation.
	// Disable the two backstop triggers only for this repository-helper assertion.
	require.NoError(t, gdb.Exec("DROP TRIGGER trg_users_package_owner_insert").Error)
	require.NoError(t, gdb.Exec("DROP TRIGGER trg_users_package_owner_update").Error)
	badAttach := makeCustomer("p1a-attach-foreign", foreign.ID)
	require.NoError(t, repository.NewUserRepository(gdb).Create(ctx, badAttach))
	require.ErrorIs(t, repo.AttachCustomer(ctx, r, badAttach.ID), repository.ErrPackageNotAllowed)
	switched := makeCustomer("p1a-set-own", base.ID)
	require.NoError(t, repo.CreateCustomer(ctx, r, switched))
	require.NoError(t, repo.SetCustomerPackage(ctx, switched.ID, &own.ID))
	require.ErrorIs(t, repo.SetCustomerPackage(ctx, switched.ID, &foreign.ID), repository.ErrPackageNotAllowed)
}
func p1aOwnedRow(t *testing.T, gdb *gorm.DB, owner, base, name string) *models.HostingPackage {
	t.Helper()
	p := &models.HostingPackage{ID: ids.NewULID(), Name: name, OwnerResellerID: &owner, BasePackageID: &base, DiskQuotaMB: 100, BandwidthQuotaMB: 100, MaxBackupSchedules: 0, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	require.NoError(t, gdb.Select("*").Create(p).Error)
	return p
}
func makeCustomer(name, pkg string) *models.User {
	uname := name
	return &models.User{ID: ids.NewULID(), Email: name + "@example.com", Username: &uname, PasswordHash: "x", PackageID: &pkg}
}
