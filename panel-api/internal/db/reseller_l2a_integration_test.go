//go:build integration

package db_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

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
