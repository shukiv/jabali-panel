package api

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func newDNSRecordSQLMock(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	raw, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	mock.ExpectQuery("SELECT VERSION").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	return db, mock
}

func TestCreateDNSRecord_PersistsFalseAfterGORMDefault(t *testing.T) {
	db, mock := newDNSRecordSQLMock(t)
	records := repository.NewDNSRecordRepository(db)
	ctx := context.Background()

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `dns_records`").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `dns_records`").WithArgs(
		sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
		sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), false, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
	).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectQuery("SELECT .* FROM `dns_records`").WithArgs("r1", 1).WillReturnRows(
		sqlmock.NewRows([]string{"is_enabled"}).AddRow(false),
	)
	record := &models.DNSRecord{ID: "r1", ZoneID: "z1", Name: "off", Type: "TXT", Content: "v", TTL: 300, IsEnabled: false}
	require.NoError(t, createDNSRecord(ctx, records, record))
	require.False(t, record.IsEnabled, "create response must retain the requested value after GORM mutates the struct")
	stored, err := records.FindByID(ctx, record.ID)
	require.NoError(t, err)
	require.False(t, stored.IsEnabled, "row readback must retain the requested value")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreateDNSRecord_TrueDoesNotNeedFollowUp(t *testing.T) {
	db, mock := newDNSRecordSQLMock(t)
	records := repository.NewDNSRecordRepository(db)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `dns_records`").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectQuery("SELECT .* FROM `dns_records`").WithArgs("r1", 1).WillReturnRows(
		sqlmock.NewRows([]string{"is_enabled"}).AddRow(true),
	)
	record := &models.DNSRecord{ID: "r1", ZoneID: "z1", Name: "on", Type: "TXT", Content: "v", TTL: 300, IsEnabled: true}
	require.NoError(t, createDNSRecord(context.Background(), records, record))
	require.True(t, record.IsEnabled)
	stored, err := records.FindByID(context.Background(), record.ID)
	require.NoError(t, err)
	require.True(t, stored.IsEnabled)
	require.NoError(t, mock.ExpectationsWereMet())
}
