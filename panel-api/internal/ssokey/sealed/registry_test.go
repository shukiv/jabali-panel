package sealed

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifsecret"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"github.com/DATA-DOG/go-sqlmock"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestRotateRegistryValues(t *testing.T) {
	db, mock := mockDB(t)
	a, b := testKey(1), testKey(2)
	mock.ExpectBegin()
	for _, entry := range Registry {
		id := rowID(entry)
		original := plaintextFor(entry)
		sealedValue := sealForTest(t, entry, original, &a)
		expectSelect(mock, entry, sqlmock.NewRows([]string{entry.IDColumn, entry.Column}).AddRow(id, sealedValue))
		mock.ExpectExec("UPDATE .*").WithArgs(sealedArgument{entry: entry, key: &b, plaintext: original}, id).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectCommit()
	counts, err := Rotate(context.Background(), db, &a, &b)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range Registry {
		if counts[entry.Table+"."+entry.Column] != 1 {
			t.Errorf("count for %s.%s = %d", entry.Table, entry.Column, counts[entry.Table+"."+entry.Column])
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRotateRollsBackOnUndecryptableRow(t *testing.T) {
	db, mock := mockDB(t)
	a, b := testKey(3), testKey(4)
	first, bad := Registry[0], Registry[2]
	mock.ExpectBegin()
	firstPlain := plaintextFor(first)
	firstValue := sealForTest(t, first, firstPlain, &a)
	expectSelect(mock, first, sqlmock.NewRows([]string{first.IDColumn, first.Column}).AddRow(rowID(first), firstValue))
	mock.ExpectExec("UPDATE .*").WithArgs(sealedArgument{entry: first, key: &b, plaintext: firstPlain}, rowID(first)).WillReturnResult(sqlmock.NewResult(0, 1))
	second := Registry[1]
	expectSelect(mock, second, sqlmock.NewRows([]string{second.IDColumn, second.Column}))
	expectSelect(mock, bad, sqlmock.NewRows([]string{bad.IDColumn, bad.Column}).AddRow(rowID(bad), []byte("not-an-envelope")))
	mock.ExpectRollback()
	_, err := Rotate(context.Background(), db, &a, &b)
	if err == nil || !strings.Contains(err.Error(), "automation_tokens.secret_enc") || !strings.Contains(err.Error(), rowID(bad)) {
		t.Fatalf("unexpected rollback error: %v", err)
	}
	if strings.Contains(err.Error(), "not-an-envelope") {
		t.Fatalf("error contains stored value: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDryRunDoesNotWrite(t *testing.T) {
	db, mock := mockDB(t)
	a := testKey(5)
	for _, entry := range Registry {
		value := sealForTest(t, entry, plaintextFor(entry), &a)
		expectSelect(mock, entry, sqlmock.NewRows([]string{entry.IDColumn, entry.Column}).AddRow(rowID(entry), value))
	}
	counts, err := DryRun(context.Background(), db, &a)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range Registry {
		if counts[entry.Table+"."+entry.Column] != 1 {
			t.Errorf("count for %s.%s = %d", entry.Table, entry.Column, counts[entry.Table+"."+entry.Column])
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func mockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	gdb, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: raw, SkipInitializeWithVersion: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return gdb, mock
}

func rowID(entry Entry) string {
	if entry.Table == "server_settings" {
		return "1"
	}
	return "row-" + entry.Table + "-" + entry.Column
}

func expectSelect(mock sqlmock.Sqlmock, entry Entry, rows *sqlmock.Rows) {
	query := fmt.Sprintf("SELECT .* FROM .* WHERE %s IS NOT NULL", regexp.QuoteMeta(entry.Column))
	mock.ExpectQuery(query).WillReturnRows(rows)
}

type sealedArgument struct {
	entry     Entry
	key       *ssokey.Key
	plaintext []byte
}

func (m sealedArgument) Match(value driver.Value) bool {
	var raw []byte
	switch v := value.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return false
	}
	plain, err := open(m.entry, raw, m.key)
	if err != nil {
		return false
	}
	if m.entry.Kind == JSONFields {
		var got, want models.NotificationChannelConfig
		if json.Unmarshal(plain, &got) != nil || json.Unmarshal(m.plaintext, &want) != nil {
			return false
		}
		return got.Bearer == want.Bearer && got.HMACSecret == want.HMACSecret && got.SMTPPassword == want.SMTPPassword && got.BotToken == want.BotToken
	}
	return bytes.Equal(plain, m.plaintext)
}

func plaintextFor(entry Entry) []byte {
	if entry.Kind == JSONFields {
		b, _ := json.Marshal(models.NotificationChannelConfig{Bearer: "bearer-secret", HMACSecret: "hmac-secret", SMTPPassword: "smtp-secret", BotToken: "bot-secret"})
		return b
	}
	return []byte(entry.Table + "." + entry.Column)
}

func sealForTest(t *testing.T, entry Entry, plaintext []byte, key *ssokey.Key) []byte {
	t.Helper()
	if entry.Kind == Raw {
		value, err := key.Seal(plaintext)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	var cfg models.NotificationChannelConfig
	if err := json.Unmarshal(plaintext, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := notifsecret.Seal(&cfg, *key); err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func testKey(b byte) ssokey.Key {
	var key ssokey.Key
	for i := range key {
		key[i] = b
	}
	return key
}
