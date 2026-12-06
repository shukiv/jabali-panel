package main

import (
	"bytes"
	"context"
	"database/sql/driver"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func wafDetectCLIDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)

	savedDB, savedCfg := sharedDB, sharedCfg
	t.Cleanup(func() { sharedDB, sharedCfg = savedDB, savedCfg })
	sharedDB = gdb
	sharedCfg = &config.Config{}
	return gdb, mock
}

var crsHostModeQuery = regexp.QuoteMeta("SELECT * FROM `crs_host_modes` ORDER BY host asc")

func crsHostModeTestRows(rows ...[]driver.Value) *sqlmock.Rows {
	r := sqlmock.NewRows([]string{"id", "host", "mode", "note", "created_at", "updated_at"})
	for _, row := range rows {
		r.AddRow(row...)
	}
	return r
}

func crsExclusionTestRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "host", "uri_prefix", "rule_id", "note", "wp_login_only", "created_at", "updated_at"})
}

// GH #2640(a): a host that exists only through a domain's detection-only switch
// cannot be cleared as if it were a stored host-mode row, and the domain row
// keeps its flag.
func TestAppSecHostModeClear_DomainDerivedHostFails(t *testing.T) {
	_, mock := wafDetectCLIDB(t)
	mock.ExpectQuery(crsHostModeQuery).WillReturnRows(crsHostModeTestRows())
	mock.ExpectQuery(crsHostModeQuery).WillReturnRows(crsHostModeTestRows())
	mock.ExpectQuery(regexp.QuoteMeta("SELECT `name` FROM `domains` WHERE waf_detect = ? ORDER BY name asc")).
		WithArgs(true).
		WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("shop.example"))

	var out bytes.Buffer
	cmd := newAppSecHostModeClearCmd()
	cmd.SetArgs([]string{"--host", "shop.example"})
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.Execute()
	require.Error(t, err)
	require.Contains(t, err.Error(),
		"shop.example is in detection-only through its domain's switch: turn it off under Edit Domain → Security")
	require.NoError(t, mock.ExpectationsWereMet(), "no row write should have run")
}

// Addition 1: the operator file renderer draws a waf_detect domain and its www
// through the real CRSHostModeRepository.List union.
func TestRenderConfig_IncludesWafDetectDomain(t *testing.T) {
	gdb, mock := wafDetectCLIDB(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM `crs_rule_exclusions` ORDER BY host asc, uri_prefix asc, rule_id asc")).
		WillReturnRows(crsExclusionTestRows())
	mock.ExpectQuery(crsHostModeQuery).WillReturnRows(crsHostModeTestRows())
	mock.ExpectQuery(regexp.QuoteMeta("SELECT `name` FROM `domains` WHERE waf_detect = ? ORDER BY name asc")).
		WithArgs(true).
		WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("shop.example"))

	ctx := context.Background()
	excl, err := repository.NewCRSRuleExclusionRepository(gdb).List(ctx)
	require.NoError(t, err)
	rows, err := repository.NewCRSHostModeRepository(gdb).List(ctx)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	list := make([]appseccfg.Exclusion, 0, len(excl))
	for _, row := range excl {
		list = append(list, appsecops.ExclusionOf(row))
	}
	modes := make([]appseccfg.HostMode, 0, len(rows))
	for _, row := range rows {
		modes = append(modes, appseccfg.HostMode{Host: row.Host, Mode: row.Mode, Note: row.Note})
	}

	dir := t.TempDir()
	builtin := filepath.Join(dir, "jabali-before.conf")
	operator := filepath.Join(dir, "jabali-operator-before.conf")
	var out bytes.Buffer
	_, err = reconcileCRSBeforeFiles(&out, builtin, operator, list, modes, true)
	require.NoError(t, err)

	body, err := os.ReadFile(operator)
	require.NoError(t, err)
	require.Contains(t, string(body), "shop.example")
	require.Contains(t, string(body), "www.shop.example")
	require.True(t, strings.Count(string(body), "shop.example") >= 2, "both hosts render: %s", body)
}
