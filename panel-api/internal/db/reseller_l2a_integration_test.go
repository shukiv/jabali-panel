//go:build integration

package db_test

import (
	"context"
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
