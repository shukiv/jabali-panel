package sealed

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifsecret"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRotateRegistryValues(t *testing.T) {
	db := testDB(t)
	a, b := testKey(1), testKey(2)
	plaintexts := seedAll(t, db, &a)
	counts, err := Rotate(context.Background(), db, &a, &b)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range Registry {
		if counts[entry.Table+"."+entry.Column] == 0 {
			t.Errorf("no count for %s.%s", entry.Table, entry.Column)
		}
		rows, err := readRows(db, entry)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			plain, err := open(entry, row.Value, &b)
			if err != nil {
				t.Errorf("new key can't open %s.%s row %s: %v", entry.Table, entry.Column, row.ID, err)
				continue
			}
			if _, err := open(entry, row.Value, &a); err == nil {
				t.Errorf("old key opened %s.%s row %s", entry.Table, entry.Column, row.ID)
			}
			want := plaintexts[entry.Table+"."+entry.Column]
			if entry.Kind == JSONFields {
				var cfg models.NotificationChannelConfig
				if err := json.Unmarshal(plain, &cfg); err != nil {
					t.Fatal(err)
				}
				if cfg.Bearer != "bearer-secret" || cfg.SMTPPassword != "smtp-secret" {
					t.Errorf("notification plaintext changed: %#v", cfg)
				}
			} else if string(plain) != want {
				t.Errorf("%s.%s plaintext = %q, want %q", entry.Table, entry.Column, plain, want)
			}
		}
	}
}

func TestRotateRollsBackOnUndecryptableRow(t *testing.T) {
	db := testDB(t)
	a, b := testKey(3), testKey(4)
	seedAll(t, db, &a)
	if err := db.Exec("UPDATE automation_tokens SET secret_enc = ? WHERE id = ?", []byte("not-an-envelope"), "row-automation_tokens-secret_enc").Error; err != nil {
		t.Fatal(err)
	}
	err := func() error { _, e := Rotate(context.Background(), db, &a, &b); return e }()
	if err == nil || !strings.Contains(err.Error(), "automation_tokens.secret_enc") || !strings.Contains(err.Error(), "row-automation_tokens-secret_enc") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), "secret") && !strings.Contains(err.Error(), "secret_enc") {
		t.Fatalf("error may include a value: %v", err)
	}
	var result struct {
		Value []byte `gorm:"column:mysqladmin_password_enc"`
	}
	if err := db.Raw("SELECT mysqladmin_password_enc FROM users WHERE id = ?", "row-users-mysqladmin_password_enc").Scan(&result).Error; err != nil {
		t.Fatal(err)
	}
	plain, openErr := a.Open(result.Value)
	if openErr != nil || string(plain) != "users.mysqladmin_password_enc" {
		t.Fatalf("earlier row changed despite rollback: %q, %v", plain, openErr)
	}
}

func TestDryRunDoesNotWrite(t *testing.T) {
	db := testDB(t)
	a, _ := testKey(5), testKey(6)
	seedAll(t, db, &a)
	before := make(map[string]string)
	for _, e := range Registry {
		rows, err := readRows(db, e)
		if err != nil {
			t.Fatal(err)
		}
		before[e.Table+"."+e.Column] = fmt.Sprintf("%x", rows[0].Value)
	}
	counts, err := DryRun(context.Background(), db, &a)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range Registry {
		rows, err := readRows(db, e)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%x", rows[0].Value) != before[e.Table+"."+e.Column] {
			t.Errorf("dry-run wrote %s.%s", e.Table, e.Column)
		}
		if counts[e.Table+"."+e.Column] != 1 {
			t.Errorf("count %s.%s = %d", e.Table, e.Column, counts[e.Table+"."+e.Column])
		}
	}
}

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "rotate.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		"CREATE TABLE users (id TEXT PRIMARY KEY, mysqladmin_password_enc BLOB, pgadmin_password_enc BLOB)",
		"CREATE TABLE automation_tokens (id TEXT PRIMARY KEY, secret_enc BLOB)",
		"CREATE TABLE backup_destinations (id TEXT PRIMARY KEY, password_enc BLOB)",
		"CREATE TABLE server_settings (id INTEGER PRIMARY KEY, cf_api_token_enc BLOB, smarthost_password_enc BLOB)",
		"CREATE TABLE domain_git_repos (domain_id TEXT PRIMARY KEY, token_enc BLOB)",
		"CREATE TABLE domain_git_webhooks (domain_id TEXT PRIMARY KEY, secret_enc BLOB)",
		"CREATE TABLE user_cloudflare_tokens (user_id TEXT PRIMARY KEY, token_enc BLOB)",
		"CREATE TABLE mailboxes (id TEXT PRIMARY KEY, password_enc BLOB)",
		"CREATE TABLE notification_channels (id TEXT PRIMARY KEY, config_json BLOB)",
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func seedAll(t *testing.T, db *gorm.DB, key *ssokey.Key) map[string]string {
	t.Helper()
	plains := map[string]string{}
	inserted := map[string]bool{}
	for _, entry := range Registry {
		id := "row-" + entry.Table + "-" + entry.Column
		var value []byte
		if entry.Kind == Raw {
			plain := entry.Table + "." + entry.Column
			plains[entry.Table+"."+entry.Column] = plain
			var err error
			value, err = key.Seal([]byte(plain))
			if err != nil {
				t.Fatal(err)
			}
		} else {
			cfg := models.NotificationChannelConfig{Bearer: "bearer-secret", SMTPPassword: "smtp-secret"}
			if err := notifsecret.Seal(&cfg, *key); err != nil {
				t.Fatal(err)
			}
			value, _ = json.Marshal(cfg)
		}
		if entry.Table == "server_settings" {
			if inserted[entry.Table] {
				if err := db.Table(entry.Table).Where("id = 1").Update(entry.Column, value).Error; err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := db.Exec("INSERT INTO server_settings (id, "+entry.Column+") VALUES (1, ?)", value).Error; err != nil {
				t.Fatal(err)
			}
			inserted[entry.Table] = true
			continue
		}
		idValue := id
		if entry.Table == "users" && inserted[entry.Table] { // One row per users secret column.
			if err := db.Table(entry.Table).Where("id = ?", "row-users-mysqladmin_password_enc").Update(entry.Column, value).Error; err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := db.Table(entry.Table).Create(map[string]any{entry.IDColumn: idValue, entry.Column: value}).Error; err != nil {
			t.Fatal(err)
		}
		inserted[entry.Table] = true
	}
	return plains
}

func testKey(b byte) ssokey.Key {
	var key ssokey.Key
	for i := range key {
		key[i] = b
	}
	return key
}
