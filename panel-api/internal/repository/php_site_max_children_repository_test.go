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

// GH #2680: the package's site cap is written by Update, so its column must be in
// the Select allowlist or it silently never persists.
func TestPackage_Update_WritesFpmSiteMaxChildren(t *testing.T) {
	db, mock, raw := newMockPackageDB(t)
	defer raw.Close()
	// Update locks the package, writes it, then locks its derived packages.
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* FROM `hosting_packages` WHERE id = .* FOR UPDATE").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow("p1", "p"))
	mock.ExpectExec("UPDATE `hosting_packages` SET .*`fpm_site_max_children`=\\?").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT .* FROM `hosting_packages` WHERE base_package_id = .* FOR UPDATE").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectCommit()

	err := NewPackageRepository(db).Update(context.Background(), &models.HostingPackage{ID: "p1", Name: "p", FpmSiteMaxChildren: 3})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// GH #2680: SetPHPMaxChildren writes the per-domain cap; nil clears it to NULL.
func TestDomain_SetPHPMaxChildren_WritesTheColumn(t *testing.T) {
	v := uint32(12)
	for _, tc := range []struct {
		name  string
		value *uint32
	}{{"set", &v}, {"clear", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, raw := newMockPackageDB(t)
			defer raw.Close()
			mock.ExpectBegin()
			mock.ExpectExec("UPDATE `domains` SET .*`php_max_children`=\\?").
				WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()

			require.NoError(t, NewDomainRepository(db).SetPHPMaxChildren(context.Background(), "d1", tc.value))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// GH #2680: the generic domain Update must never write php_max_children, so a
// tenant's domain save cannot change the admin's per-domain cap. The matcher
// fails the statement outright if the column shows up in it.
func TestDomain_Update_NeverWritesPHPMaxChildren(t *testing.T) {
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(
		func(expectedSQL, actualSQL string) error {
			if strings.Contains(actualSQL, "php_max_children") {
				return errors.New("php_max_children written by the generic domain Update")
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

	v := uint32(9)
	require.NoError(t, NewDomainRepository(db).Update(context.Background(), &models.Domain{ID: "d1", Name: "ex.test", PHPMaxChildren: &v}))
	require.NoError(t, mock.ExpectationsWereMet())
}
