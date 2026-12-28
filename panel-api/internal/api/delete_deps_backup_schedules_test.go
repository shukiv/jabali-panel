package api

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Every account delete reaches userops.DeleteCascade through one of these
// dependency builders: the admin handler (the reseller's customer delete calls
// the same userHandler.delete) and the automation billing route. Each must
// carry the schedule repository and the notifier, or deleting the last account
// of a schedule would leave it enabled with an empty list.
func TestDeleteDeps_CarryBackupScheduleGuard(t *testing.T) {
	repo := repository.NewBackupScheduleRepository(nil)

	h := &userHandler{cfg: UserHandlerConfig{BackupSchedules: repo}}
	require.NotNil(t, h.userDeleteDeps().BackupSchedules, "admin and reseller delete")

	dd := billingDeleteDeps(AutomationConfig{BackupSchedules: repo})
	require.NotNil(t, dd.BackupSchedules, "automation delete")
}
