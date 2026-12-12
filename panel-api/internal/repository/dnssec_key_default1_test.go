package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestDNSSECKeyReplaceAll_PersistsInactiveKey(t *testing.T) {
	raw, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	mock.ExpectQuery("SELECT VERSION").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `domain_dnssec_keys`").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO `domain_dnssec_keys`").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE `domain_dnssec_keys` SET `active`=\\?").WithArgs(false, "d1", 7).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	keys := []models.DomainDNSSECKey{{
		KeyTag: 7, KeyType: "KSK", Algorithm: 13, PublicKey: "public", Active: false, ObservedAt: time.Now().UTC(),
	}}
	require.NoError(t, NewDNSSECKeyRepository(db).ReplaceAll(context.Background(), "d1", keys))
	require.False(t, keys[0].Active)
	require.NoError(t, mock.ExpectationsWereMet())
}
