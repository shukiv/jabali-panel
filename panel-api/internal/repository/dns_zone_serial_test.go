package repository_test

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestDNSZoneRepository_UpdateSerialUpdatesOnlySerial(t *testing.T) {
	gdb, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := repository.NewDNSZoneRepository(gdb)

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `dns_zones` SET `serial`=\\? WHERE id = \\?").
		WithArgs(int64(123456), "zone-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	require.NoError(t, repo.UpdateSerial(context.Background(), "zone-1", 123456))
	require.NoError(t, mock.ExpectationsWereMet())
}
