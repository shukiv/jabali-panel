package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestMigrationJobRepo_ListActiveBySource(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewMigrationJobRepository(gdb)

	createdNewest := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	createdOlder := createdNewest.Add(-time.Hour)
	columns := []string{"id", "source_kind", "source_host", "source_user", "state", "created_at"}
	rows := sqlmock.NewRows(columns).
		AddRow("new", models.MigrationSourceCpanel, "", "source", models.MigrationStateDegraded, createdNewest).
		AddRow("old", models.MigrationSourceCpanel, "", "source", models.MigrationStatePending, createdOlder)
	mock.ExpectQuery("SELECT \\* FROM `migration_jobs` WHERE source_kind = \\? AND source_host = \\? AND source_user = \\? AND state NOT IN \\(\\?,\\?,\\?,\\?\\) ORDER BY created_at DESC").
		WithArgs(models.MigrationSourceCpanel, "", "source", models.MigrationStateDraft, models.MigrationStateDone, models.MigrationStateFailed, models.MigrationStateCancelled).
		WillReturnRows(rows)

	got, err := repo.ListActiveBySource(context.Background(), models.MigrationSourceCpanel, "", "source")
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "new", got[0].ID)
	require.Equal(t, models.MigrationStateDegraded, got[0].State)
	require.Equal(t, "old", got[1].ID)
	require.Equal(t, models.MigrationStatePending, got[1].State)
	require.NoError(t, mock.ExpectationsWereMet())
}
