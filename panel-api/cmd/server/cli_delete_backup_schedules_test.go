package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// `jabali user delete` disables an account backup schedule left with no
// account, like the panel's delete does.
func TestCLIDeleteDeps_CarryBackupScheduleGuard(t *testing.T) {
	require.NotNil(t, cliDeleteDeps().BackupSchedules)
}
