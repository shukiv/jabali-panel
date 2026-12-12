package main

import (
	"context"
	"encoding/json"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
)

func domainCacheTestDB(t *testing.T, domainName string) *sqlmock.Sqlmock {
	t.Helper()
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery("SELECT \\* FROM `domains` WHERE id = \\?").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "user_id"}))
	if domainName != "" {
		mock.ExpectQuery("SELECT \\* FROM `domains` WHERE name = \\?").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "user_id"}).AddRow("01AAAAAAAAAAAAAAAAAAAAAAAA", domainName, "01BBBBBBBBBBBBBBBBBBBBBBBB"))
	} else {
		mock.ExpectQuery("SELECT \\* FROM `domains` WHERE name = \\?").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "user_id"}))
	}
	previous := sharedDB
	sharedDB = gdb
	t.Cleanup(func() { sharedDB = previous })
	return &mock
}

func TestDomainCachePurgeCommand(t *testing.T) {
	mock := domainCacheTestDB(t, "example.test")
	client := agent.NewMockClient().On("nginx.cache.purge", map[string]any{"ok": true})
	previousCall := domainCacheAgentCall
	domainCacheAgentCall = func(ctx context.Context, command string, params any) error {
		_, err := client.Call(ctx, command, params)
		return err
	}
	t.Cleanup(func() { domainCacheAgentCall = previousCall })

	cmd := newDomainCachePurgeCmd()
	cmd.SetContext(context.Background())
	if err := cmd.Flags().Set("path", "/one"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("path", "/two"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, []string{"example.test"}); err != nil {
		t.Fatal(err)
	}
	calls := client.Calls()
	if len(calls) != 1 || calls[0].Command != "nginx.cache.purge" {
		t.Fatalf("calls = %+v, want one nginx.cache.purge call", calls)
	}
	var params struct {
		Domain string   `json:"domain"`
		Paths  []string `json:"paths"`
	}
	if err := json.Unmarshal(calls[0].Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.Domain != "example.test" || len(params.Paths) != 2 || params.Paths[0] != "/one" || params.Paths[1] != "/two" {
		t.Fatalf("params = %+v", params)
	}
	client.Reset()
	client.On("nginx.cache.purge", map[string]any{"ok": true})
	(*mock).ExpectQuery("SELECT \\* FROM `domains` WHERE id = \\?").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "user_id"}))
	(*mock).ExpectQuery("SELECT \\* FROM `domains` WHERE name = \\?").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "user_id"}).AddRow("01AAAAAAAAAAAAAAAAAAAAAAAA", "example.test", "01BBBBBBBBBBBBBBBBBBBBBBBB"))
	cmd = newDomainCachePurgeCmd()
	cmd.SetContext(context.Background())
	if err := cmd.RunE(cmd, []string{"example.test"}); err != nil {
		t.Fatal(err)
	}
	calls = client.Calls()
	if len(calls) != 1 || string(calls[0].Params) != `{"domain":"example.test","paths":[]}` {
		t.Fatalf("whole-domain params = %s, want empty paths array", calls[0].Params)
	}
	if err := (*mock).ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDomainCachePurgeRejectsBadPathBeforeAgentCall(t *testing.T) {
	domainCacheTestDB(t, "example.test")
	calls := 0
	previousCall := domainCacheAgentCall
	domainCacheAgentCall = func(context.Context, string, any) error { calls++; return nil }
	t.Cleanup(func() { domainCacheAgentCall = previousCall })
	cmd := newDomainCachePurgeCmd()
	cmd.SetContext(context.Background())
	if err := cmd.Flags().Set("path", "relative"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, []string{"example.test"}); err == nil {
		t.Fatal("invalid path unexpectedly succeeded")
	}
	if calls != 0 {
		t.Fatalf("agent calls = %d, want 0", calls)
	}
}

func TestDomainCachePurgeUnknownDomainReturnsError(t *testing.T) {
	mock := domainCacheTestDB(t, "")
	calls := 0
	previousCall := domainCacheAgentCall
	domainCacheAgentCall = func(context.Context, string, any) error { calls++; return nil }
	t.Cleanup(func() { domainCacheAgentCall = previousCall })
	cmd := newDomainCachePurgeCmd()
	cmd.SetContext(context.Background())
	if err := cmd.RunE(cmd, []string{"missing.test"}); err == nil {
		t.Fatal("unknown domain unexpectedly succeeded")
	}
	if calls != 0 {
		t.Fatalf("agent calls = %d, want 0", calls)
	}
	if err := (*mock).ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateDomainCachePath(t *testing.T) {
	for _, path := range []string{"", "relative", "/has space", "/has\nnewline", "/with..traversal", "/" + string(make([]byte, 1025))} {
		if err := validateDomainCachePath(path); err == nil {
			t.Errorf("validateDomainCachePath(%q) unexpectedly succeeded", path)
		}
	}
	if err := validateDomainCachePath("/valid/path"); err != nil {
		t.Fatal(err)
	}
}
