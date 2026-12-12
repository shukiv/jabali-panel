package domainops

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

func TestPersistDomainSSLShadow_FalseSurvivesGORMCreate(t *testing.T) {
	raw, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	mock.ExpectQuery("SELECT VERSION").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	domains := repository.NewDomainRepository(db)
	ctx := context.Background()
	domain := &models.Domain{ID: "d1", UserID: "u1", Name: "example.test", SSLMode: models.SSLModeNone, SSLEnabled: false}
	wantedSSL := domain.SSLEnabled

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `domains`").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `domains` SET").WithArgs(false, "none", sqlmock.AnyArg(), "d1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectQuery("SELECT .* FROM `domains`").WithArgs("d1", 1).WillReturnRows(
		sqlmock.NewRows([]string{"ssl_enabled"}).AddRow(false),
	)
	require.NoError(t, domains.Create(ctx, domain))
	require.NoError(t, persistDomainSSLShadow(ctx, domains, domain, wantedSSL))
	require.False(t, domain.SSLEnabled)
	stored, err := domains.FindByID(ctx, domain.ID)
	require.NoError(t, err)
	require.False(t, stored.SSLEnabled)
	require.NoError(t, mock.ExpectationsWereMet())
}
