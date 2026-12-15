//go:build integration

package db_test

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestResellerAttachPersistsParentAndCount(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	resellerID := seedAccount(t, gdb, "persistowner", false, true, nil)
	customerID := seedAccount(t, gdb, "persistcustomer", false, false, nil)
	packageID := seedPackage(t, gdb, "persist-package")
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", packageID).Updates(map[string]any{
		"disk_quota_mb": uint32(100), "bandwidth_quota_mb": uint32(200),
	}).Error)
	resellers := repository.NewResellerRepository(gdb)
	require.NoError(t, resellers.SetQuota(ctx, models.ResellerQuota{ResellerID: resellerID, MaxAccounts: 1, MaxDiskMB: 100, MaxBandwidthMB: 200}))
	require.NoError(t, resellers.SetAllowedPackages(ctx, resellerID, []string{packageID}))
	require.NoError(t, gdb.Model(&models.User{}).Where("id = ?", customerID).Update("package_id", packageID).Error)

	require.NoError(t, resellers.AttachCustomer(ctx, resellerID, customerID))
	attached, err := repository.NewUserRepository(gdb).FindByID(ctx, customerID)
	require.NoError(t, err)
	require.NotNil(t, attached.ParentUserID)
	require.Equal(t, resellerID, *attached.ParentUserID)
	count, err := resellers.CountCustomers(ctx, resellerID)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

func TestResellerAttachImportedStyleAccountPreservesExistingRows(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	resellerID := seedAccount(t, gdb, "importowner", false, true, nil)
	customerID := seedAccount(t, gdb, "importcustomer", false, false, nil)
	packageID := seedPackage(t, gdb, "import-package")
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", packageID).Updates(map[string]any{
		"disk_quota_mb": uint32(100), "bandwidth_quota_mb": uint32(200),
	}).Error)
	resellers := repository.NewResellerRepository(gdb)
	require.NoError(t, resellers.SetQuota(ctx, models.ResellerQuota{ResellerID: resellerID, MaxAccounts: 1, MaxDiskMB: 100, MaxBandwidthMB: 200}))
	require.NoError(t, resellers.SetAllowedPackages(ctx, resellerID, []string{packageID}))
	require.NoError(t, gdb.Model(&models.User{}).Where("id = ?", customerID).Update("package_id", packageID).Error)

	userRepo := repository.NewUserRepository(gdb)
	beforeUser, err := userRepo.FindByID(ctx, customerID)
	require.NoError(t, err)
	domain := &models.Domain{ID: ids.NewULID(), UserID: customerID, Name: "imported.example.com", EmailEnabled: true}
	require.NoError(t, repository.NewDomainRepository(gdb).Create(ctx, domain))
	database := &models.Database{ID: ids.NewULID(), UserID: customerID, Name: "imported_db"}
	require.NoError(t, repository.NewDatabaseRepository(gdb).Create(ctx, database))
	now := time.Now().UTC()
	mailbox := &models.Mailbox{
		ID: ids.NewULID(), DomainID: domain.ID, LocalPart: "web1", EmailCached: "web1@imported.example.com",
		PasswordHash: "imported-hash", QuotaBytes: 1 << 24, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, repository.NewMailboxRepository(gdb).Create(ctx, mailbox))

	var beforeDomains []models.Domain
	var beforeDatabases []models.Database
	var beforeMailboxes []models.Mailbox
	require.NoError(t, gdb.Where("user_id = ?", customerID).Find(&beforeDomains).Error)
	require.NoError(t, gdb.Where("user_id = ?", customerID).Find(&beforeDatabases).Error)
	require.NoError(t, gdb.Joins("JOIN domains ON domains.id = mailboxes.domain_id").Where("domains.user_id = ?", customerID).Find(&beforeMailboxes).Error)

	require.NoError(t, resellers.AttachCustomer(ctx, resellerID, customerID))
	afterUser, err := userRepo.FindByID(ctx, customerID)
	require.NoError(t, err)
	require.NotNil(t, afterUser.ParentUserID)
	require.Equal(t, resellerID, *afterUser.ParentUserID)
	beforeUser.ParentUserID = afterUser.ParentUserID
	beforeUser.UpdatedAt = afterUser.UpdatedAt
	require.True(t, reflect.DeepEqual(*beforeUser, *afterUser), "customer row should change only in its reseller parent")
	var afterDomains []models.Domain
	var afterDatabases []models.Database
	var afterMailboxes []models.Mailbox
	require.NoError(t, gdb.Where("user_id = ?", customerID).Find(&afterDomains).Error)
	require.NoError(t, gdb.Where("user_id = ?", customerID).Find(&afterDatabases).Error)
	require.NoError(t, gdb.Joins("JOIN domains ON domains.id = mailboxes.domain_id").Where("domains.user_id = ?", customerID).Find(&afterMailboxes).Error)
	require.Equal(t, beforeDomains, afterDomains)
	require.Equal(t, beforeDatabases, afterDatabases)
	require.Equal(t, beforeMailboxes, afterMailboxes)
}

func TestResellerAttachConcurrentAccountQuota(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	resellerID := seedAccount(t, gdb, "quotaowner", false, true, nil)
	packageID := seedPackage(t, gdb, "quota-package")
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", packageID).Updates(map[string]any{
		"disk_quota_mb": uint32(100), "bandwidth_quota_mb": uint32(200),
	}).Error)
	resellers := repository.NewResellerRepository(gdb)
	require.NoError(t, resellers.SetQuota(ctx, models.ResellerQuota{ResellerID: resellerID, MaxAccounts: 1, MaxDiskMB: 100, MaxBandwidthMB: 200}))
	require.NoError(t, resellers.SetAllowedPackages(ctx, resellerID, []string{packageID}))

	customers := []string{seedAccount(t, gdb, "quotaone", false, false, nil), seedAccount(t, gdb, "quotatwo", false, false, nil)}
	for _, id := range customers {
		require.NoError(t, gdb.Model(&models.User{}).Where("id = ?", id).Update("package_id", packageID).Error)
	}
	var wg sync.WaitGroup
	results := make(chan error, len(customers))
	for _, id := range customers {
		wg.Add(1)
		go func(userID string) { defer wg.Done(); results <- resellers.AttachCustomer(ctx, resellerID, userID) }(id)
	}
	wg.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
		}
	}
	require.Equal(t, 1, succeeded, "the reseller row lock must serialize quota allocation")
	n, err := resellers.CountCustomers(ctx, resellerID)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}

func TestResellerCreateCustomerAtomicQuota(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	resellerID := seedAccount(t, gdb, "createowner", false, true, nil)
	packageID := seedPackage(t, gdb, "create-package")
	require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", packageID).Updates(map[string]any{"disk_quota_mb": uint32(100), "bandwidth_quota_mb": uint32(200)}).Error)
	resellers := repository.NewResellerRepository(gdb)
	require.NoError(t, resellers.SetQuota(ctx, models.ResellerQuota{ResellerID: resellerID, MaxAccounts: 1, MaxDiskMB: 100, MaxBandwidthMB: 200}))
	require.NoError(t, resellers.SetAllowedPackages(ctx, resellerID, []string{packageID}))

	users := []models.User{}
	for _, username := range []string{"createone", "createtwo"} {
		name := username
		users = append(users, models.User{ID: ids.NewULID(), Email: username + "@example.com", Username: &name, PasswordHash: "x", PackageID: &packageID})
	}
	var wg sync.WaitGroup
	results := make(chan error, len(users))
	for i := range users {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results <- resellers.CreateCustomer(ctx, resellerID, &users[i]) }(i)
	}
	wg.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
		}
	}
	require.Equal(t, 1, succeeded, "the reseller row lock must serialize creates against allocated quota")
	count, err := resellers.CountCustomers(ctx, resellerID)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	for _, u := range users {
		if u.ParentUserID == nil {
			continue
		}
		created, findErr := repository.NewUserRepository(gdb).FindByID(ctx, u.ID)
		require.NoError(t, findErr)
		require.Equal(t, resellerID, *created.ParentUserID)
		require.Equal(t, packageID, *created.PackageID)
	}
}

func TestResellerCreateCustomerRejectsInvalidAllocation(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	resellers := repository.NewResellerRepository(gdb)
	type setup struct {
		name            string
		quota           models.ResellerQuota
		disk, bandwidth uint32
		suspended       bool
		allowed         bool
		want            error
	}
	cases := []setup{
		{name: "package not allowed", quota: models.ResellerQuota{MaxAccounts: 10, MaxDiskMB: 1000, MaxBandwidthMB: 1000}, disk: 100, bandwidth: 200, want: repository.ErrPackageNotAllowed},
		{name: "account quota", quota: models.ResellerQuota{MaxAccounts: 0, MaxDiskMB: 1000, MaxBandwidthMB: 1000}, disk: 100, bandwidth: 200, allowed: true, want: repository.ErrQuotaAccounts},
		{name: "disk quota", quota: models.ResellerQuota{MaxAccounts: 10, MaxDiskMB: 99, MaxBandwidthMB: 1000}, disk: 100, bandwidth: 200, allowed: true, want: repository.ErrQuotaDisk},
		{name: "bandwidth quota", quota: models.ResellerQuota{MaxAccounts: 10, MaxDiskMB: 1000, MaxBandwidthMB: 199}, disk: 100, bandwidth: 200, allowed: true, want: repository.ErrQuotaBandwidth},
		{name: "unlimited package", quota: models.ResellerQuota{MaxAccounts: 10, MaxDiskMB: 1000, MaxBandwidthMB: 1000}, disk: 0, bandwidth: 200, allowed: true, want: repository.ErrPackageUnlimited},
		{name: "suspended reseller", quota: models.ResellerQuota{MaxAccounts: 10, MaxDiskMB: 1000, MaxBandwidthMB: 1000}, disk: 100, bandwidth: 200, allowed: true, suspended: true, want: repository.ErrResellerSuspended},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resellerID := seedAccount(t, gdb, fmt.Sprintf("createinvalidr%d", i), false, true, nil)
			packageID := seedPackage(t, gdb, fmt.Sprintf("createinvalidp%d", i))
			require.NoError(t, gdb.Model(&models.HostingPackage{}).Where("id = ?", packageID).Updates(map[string]any{"disk_quota_mb": tc.disk, "bandwidth_quota_mb": tc.bandwidth}).Error)
			tc.quota.ResellerID = resellerID
			require.NoError(t, resellers.SetQuota(ctx, tc.quota))
			if tc.allowed {
				require.NoError(t, resellers.SetAllowedPackages(ctx, resellerID, []string{packageID}))
			}
			if tc.suspended {
				require.NoError(t, gdb.Model(&models.User{}).Where("id = ?", resellerID).Update("suspended", true).Error)
			}
			username := fmt.Sprintf("createinvalidc%d", i)
			err := resellers.CreateCustomer(ctx, resellerID, &models.User{ID: ids.NewULID(), Email: username + "@example.com", Username: &username, PasswordHash: "x", PackageID: &packageID})
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestResellerListCustomersPageMariaDB(t *testing.T) {
	gdb := resellerTestDB(t)
	ctx := context.Background()
	r1 := seedAccount(t, gdb, "pageowner1", false, true, nil)
	r2 := seedAccount(t, gdb, "pageowner2", false, true, nil)
	for _, username := range []string{"alpha", "percent%", "under_"} {
		seedAccount(t, gdb, username, false, false, &r1)
	}
	seedAccount(t, gdb, "other%", false, false, &r2)

	reads := repository.NewResellerReadRepository(gdb)
	rows, total, err := reads.ListCustomersPage(ctx, r1, "", 0, 20)
	require.NoError(t, err)
	require.EqualValues(t, 3, total)
	require.Equal(t, []string{"alpha", "percent%", "under_"}, resellerUsernames(rows))

	page, pageTotal, err := reads.ListCustomersPage(ctx, r1, "", 1, 2)
	require.NoError(t, err)
	require.EqualValues(t, 3, pageTotal)
	require.Equal(t, []string{"percent%", "under_"}, resellerUsernames(page))

	percent, percentTotal, err := reads.ListCustomersPage(ctx, r1, "%", 0, 20)
	require.NoError(t, err)
	require.EqualValues(t, 1, percentTotal)
	require.Equal(t, []string{"percent%"}, resellerUsernames(percent))

	underscore, underscoreTotal, err := reads.ListCustomersPage(ctx, r1, "_", 0, 20)
	require.NoError(t, err)
	require.EqualValues(t, 1, underscoreTotal)
	require.Equal(t, []string{"under_"}, resellerUsernames(underscore))

	other, otherTotal, err := reads.ListCustomersPage(ctx, r1, "other%", 0, 20)
	require.NoError(t, err)
	require.Zero(t, otherTotal)
	require.Empty(t, other)
}

func resellerUsernames(users []models.User) []string {
	names := make([]string, 0, len(users))
	for _, user := range users {
		if user.Username == nil {
			names = append(names, "")
		} else {
			names = append(names, *user.Username)
		}
	}
	return names
}
