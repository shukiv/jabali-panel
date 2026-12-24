// Package sealed owns the inventory and rotation logic for values sealed with
// the panel SSO key.
package sealed

import (
	"context"
	"encoding/json"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifsecret"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"gorm.io/gorm"
)

type Kind string

const (
	Raw        Kind = "raw"
	JSONFields Kind = "json-fields"
)

// Entry describes one independently sealed DB column. IDColumn is the row
// identifier reported to operators; FilterColumn/FilterValue scopes settings.
type Entry struct {
	Table, IDColumn, Column   string
	Kind                      Kind
	FilterColumn, FilterValue string
}

// Registry is the complete set of columns encrypted with the SSO key.
var Registry = []Entry{
	{Table: "users", IDColumn: "id", Column: "mysqladmin_password_enc", Kind: Raw},
	{Table: "users", IDColumn: "id", Column: "pgadmin_password_enc", Kind: Raw},
	{Table: "automation_tokens", IDColumn: "id", Column: "secret_enc", Kind: Raw},
	{Table: "backup_destinations", IDColumn: "id", Column: "password_enc", Kind: Raw},
	{Table: "server_settings", IDColumn: "id", Column: "cf_api_token_enc", Kind: Raw},
	{Table: "server_settings", IDColumn: "id", Column: "smarthost_password_enc", Kind: Raw},
	{Table: "domain_git_repos", IDColumn: "domain_id", Column: "token_enc", Kind: Raw},
	{Table: "domain_git_webhooks", IDColumn: "domain_id", Column: "secret_enc", Kind: Raw},
	{Table: "user_cloudflare_tokens", IDColumn: "user_id", Column: "token_enc", Kind: Raw},
	{Table: "user_backup_destinations", IDColumn: "id", Column: "secret_enc", Kind: Raw},
	{Table: "user_backup_destinations", IDColumn: "id", Column: "repo_password_enc", Kind: Raw},
	{Table: "mailboxes", IDColumn: "id", Column: "password_enc", Kind: Raw},
	{Table: "notification_channels", IDColumn: "id", Column: "config_json", Kind: JSONFields},
	{Table: "background_workers", IDColumn: "id", Column: "env_enc", Kind: Raw},
}

type Row struct {
	ID    string
	Value []byte
}

// Rotate rewrites all registered values in a single transaction. The returned
// counts include only non-NULL values.
func Rotate(ctx context.Context, db *gorm.DB, oldKey, newKey *ssokey.Key) (map[string]int, error) {
	counts := make(map[string]int, len(Registry))
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, entry := range Registry {
			count, err := rotateEntry(tx, entry, oldKey, newKey)
			if err != nil {
				return err
			}
			counts[entry.Table+"."+entry.Column] = count
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return counts, nil
}

// DryRun validates every non-NULL value without changing the database.
func DryRun(ctx context.Context, db *gorm.DB, key *ssokey.Key) (map[string]int, error) {
	counts := make(map[string]int, len(Registry))
	for _, entry := range Registry {
		rows, err := readRows(db.WithContext(ctx), entry)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if _, err := open(entry, row.Value, key); err != nil {
				return nil, rowError(entry, row.ID, err)
			}
		}
		counts[entry.Table+"."+entry.Column] = len(rows)
	}
	return counts, nil
}

func rotateEntry(tx *gorm.DB, entry Entry, oldKey, newKey *ssokey.Key) (int, error) {
	rows, err := readRows(tx, entry)
	if err != nil {
		return 0, fmt.Errorf("read %s.%s: %w", entry.Table, entry.Column, err)
	}
	for _, row := range rows {
		plain, err := open(entry, row.Value, oldKey)
		if err != nil {
			return 0, rowError(entry, row.ID, err)
		}
		sealed, err := seal(entry, plain, newKey)
		if err == nil {
			_, err = open(entry, sealed, newKey)
		}
		if err != nil {
			return 0, rowError(entry, row.ID, err)
		}
		q := tx.Table(entry.Table).Where(entry.IDColumn+" = ?", row.ID)
		if entry.FilterColumn != "" {
			q = q.Where(entry.FilterColumn+" = ?", entry.FilterValue)
		}
		if err := q.Update(entry.Column, sealed).Error; err != nil {
			return 0, rowError(entry, row.ID, err)
		}
	}
	return len(rows), nil
}

func readRows(db *gorm.DB, entry Entry) ([]Row, error) {
	q := db.Table(entry.Table).Select(entry.IDColumn + ", " + entry.Column).Where(entry.Column + " IS NOT NULL")
	if entry.FilterColumn != "" {
		q = q.Where(entry.FilterColumn+" = ?", entry.FilterValue)
	}
	rows, err := q.Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var row Row
		if err := rows.Scan(&row.ID, &row.Value); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func open(entry Entry, value []byte, key *ssokey.Key) ([]byte, error) {
	if entry.Kind == Raw {
		return key.Open(value)
	}
	var config models.NotificationChannelConfig
	if err := json.Unmarshal(value, &config); err != nil {
		return nil, err
	}
	if err := notifsecret.Open(&config, *key); err != nil {
		return nil, err
	}
	return json.Marshal(config)
}

func seal(entry Entry, opened []byte, key *ssokey.Key) ([]byte, error) {
	if entry.Kind == Raw {
		return key.Seal(opened)
	}
	var config models.NotificationChannelConfig
	if err := json.Unmarshal(opened, &config); err != nil {
		return nil, err
	}
	if err := notifsecret.Seal(&config, *key); err != nil {
		return nil, err
	}
	return json.Marshal(config)
}

func rowError(entry Entry, id string, err error) error {
	return fmt.Errorf("rotate %s.%s row %s: %w", entry.Table, entry.Column, id, err)
}
