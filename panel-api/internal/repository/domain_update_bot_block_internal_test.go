package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Domain.Update writes only its allowlisted columns, so a flag missing from
// the list is dropped without an error. block_ai_crawlers must be on it, and
// the request limits, which have their own writer, must not.
func TestDomainRepository_UpdateWritesBlockAICrawlers(t *testing.T) {
	var sent []string
	matcher := sqlmock.QueryMatcherFunc(func(_, actual string) error {
		sent = append(sent, actual)
		return nil
	})
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	defer raw.Close()
	mock.ExpectQuery("version").
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	d := &models.Domain{ID: "d1", Name: "example.com", BlockAICrawlers: true, RedirectWWW: true, RateLimitRPS: 9}
	require.NoError(t, NewDomainRepository(db).Update(context.Background(), d))

	var q string
	for _, s := range sent {
		if strings.HasPrefix(s, "UPDATE") {
			q = s
		}
	}
	require.Contains(t, q, "`block_ai_crawlers`=", "Update drops block_ai_crawlers: %s", q)
	require.Contains(t, q, "`redirect_www`=", "Update drops redirect_www (GH #2591): %s", q)
	require.NotContains(t, q, "rate_limit_rps", "request limits are written by SetRateLimits only")
}

// The tenant-reachable domain PATCH path calls Update, which writes only its
// Select allowlist. waf_detect must NOT be on it: only the admin WAF control
// may write the flag. Falsify by adding "waf_detect" to the Select list — the
// column appears in the emitted UPDATE and this test fails.
func TestDomainRepository_UpdateCannotWriteWafDetect(t *testing.T) {
	var sent []string
	matcher := sqlmock.QueryMatcherFunc(func(_, actual string) error {
		sent = append(sent, actual)
		return nil
	})
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	defer raw.Close()
	mock.ExpectQuery("version").
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	d := &models.Domain{ID: "d1", Name: "example.com", WafDetect: true}
	require.NoError(t, NewDomainRepository(db).Update(context.Background(), d))

	for _, s := range sent {
		if strings.HasPrefix(s, "UPDATE") {
			require.NotContains(t, s, "waf_detect", "the tenant-reachable Update must not write waf_detect: %s", s)
		}
	}
}
