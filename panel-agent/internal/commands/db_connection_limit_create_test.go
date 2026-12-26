package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A database user made with a connection_limit gets it in the CREATE
// itself, on every create path, so the account never exists unlimited.
func TestDBUserCreate_ConnectionLimit(t *testing.T) {
	hash := "*2470C0C06DEE42FD1618BB99005ADCA2EC9D1E19"
	for name, p := range map[string]map[string]any{
		"password":         {"db_user_name": "alice_u", "password": "Secret123!x", "connection_limit": 60},
		"password_hash":    {"db_user_name": "alice_u", "password_hash": hash, "connection_limit": 60},
		"create_only":      {"db_user_name": "alice_u", "password": "Secret123!x", "create_only": true, "connection_limit": 60},
		"create_only hash": {"db_user_name": "alice_u", "password_hash": hash, "create_only": true, "connection_limit": 60},
	} {
		t.Run(name, func(t *testing.T) {
			execs := recordSQLExecs(t)
			raw, _ := json.Marshal(p)
			if _, err := dbUserCreateHandler(context.Background(), raw); err != nil {
				t.Fatal(err)
			}
			sql := execs()[0].sql
			if !strings.Contains(sql, "WITH MAX_USER_CONNECTIONS 60") {
				t.Fatalf("ran %q: want WITH MAX_USER_CONNECTIONS 60", sql)
			}
		})
	}
}

func TestDBUserCreate_NoConnectionLimitChangesNothing(t *testing.T) {
	execs := recordSQLExecs(t)
	raw, _ := json.Marshal(map[string]any{"db_user_name": "alice_u", "password": "Secret123!x"})
	if _, err := dbUserCreateHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if sql := execs()[0].sql; strings.Contains(sql, "MAX_USER_CONNECTIONS") {
		t.Fatalf("ran %q without a connection_limit", sql)
	}
}

func TestDBUserCreate_ConnectionLimitOutOfRangeRefused(t *testing.T) {
	for _, n := range []int{-1, 10001} {
		execs := recordSQLExecs(t)
		raw, _ := json.Marshal(map[string]any{"db_user_name": "alice_u", "password": "Secret123!x", "connection_limit": n})
		if _, err := dbUserCreateHandler(context.Background(), raw); err == nil {
			t.Fatalf("connection_limit %d accepted", n)
		}
		if len(execs()) != 0 {
			t.Fatalf("connection_limit %d ran SQL", n)
		}
	}
}

func TestDBPgCreateRole_ConnectionLimit(t *testing.T) {
	for name, p := range map[string]map[string]any{
		"password":    {"role": "alice_u", "password": "Secret123x", "connection_limit": 25},
		"create_only": {"role": "alice_u", "password": "Secret123x", "create_only": true, "connection_limit": 25},
		"verifier":    {"role": "alice_u", "password_verifier": testSCRAM, "create_only": true, "connection_limit": 25},
	} {
		t.Run(name, func(t *testing.T) {
			stdin, _ := stubPsqlScript(t, "", 0)
			if err := pgCreateRole(t, p); err != nil {
				t.Fatal(err)
			}
			if s := readScript(t, stdin); !strings.Contains(s, "CONNECTION LIMIT 25") {
				t.Fatalf("script %q: want CONNECTION LIMIT 25", s)
			}
		})
	}
}

func TestDBPgCreateRole_NoConnectionLimitChangesNothing(t *testing.T) {
	stdin, _ := stubPsqlScript(t, "", 0)
	if err := pgCreateRole(t, map[string]any{"role": "alice_u", "password": "Secret123x"}); err != nil {
		t.Fatal(err)
	}
	if s := readScript(t, stdin); strings.Contains(s, "CONNECTION LIMIT") {
		t.Fatalf("script %q without a connection_limit", s)
	}
}
