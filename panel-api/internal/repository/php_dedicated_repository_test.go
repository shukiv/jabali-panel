package repository

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2680 phase 2: SetPHPDedicated writes both the flag and the CPU cap.
func TestDomain_SetPHPDedicated_WritesBothColumns(t *testing.T) {
	cpu := uint32(50)
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `domains` SET .*`php_cpu_quota_percent`=\\?.*`php_dedicated`=\\?|UPDATE `domains` SET .*`php_dedicated`=\\?.*`php_cpu_quota_percent`=\\?").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, NewDomainRepository(db).SetPHPDedicated(context.Background(), "d1", true, &cpu))
	require.NoError(t, mock.ExpectationsWereMet())
}

// GH #2680 phase 2: the generic domain Update never writes the dedicated
// columns, even when the in-memory struct carries them, so a tenant save or a
// restore cannot turn a dedicated master on or off.
func TestDomain_Update_NeverWritesPHPDedicated(t *testing.T) {
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(
		func(expectedSQL, actualSQL string) error {
			if strings.Contains(actualSQL, "php_dedicated") || strings.Contains(actualSQL, "php_cpu_quota_percent") {
				return errors.New("dedicated column written by the generic domain Update")
			}
			return sqlmock.QueryMatcherRegexp.Match(expectedSQL, actualSQL)
		})))
	require.NoError(t, err)
	defer raw.Close()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `domains` SET").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	cpu := uint32(20)
	require.NoError(t, NewDomainRepository(db).Update(context.Background(), &models.Domain{ID: "d1", Name: "ex.test", PHPDedicated: true, PHPCPUQuotaPercent: &cpu}))
	require.NoError(t, mock.ExpectationsWereMet())
}
