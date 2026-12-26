package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestDBUserRevokeHandler(t *testing.T) {
	tests := []struct {
		name      string
		input     dbUserRevokeParams
		wantError bool
		wantCode  string
	}{
		{
			name: "invalid: empty db_name",
			input: dbUserRevokeParams{
				DBName:     "",
				DBUserName: "testuser",
				GrantLevel: "rw",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: db_name starts with digit",
			input: dbUserRevokeParams{
				DBName:     "1testdb",
				DBUserName: "testuser",
				GrantLevel: "rw",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: db_name contains semicolon",
			input: dbUserRevokeParams{
				DBName:     "test;db",
				DBUserName: "testuser",
				GrantLevel: "rw",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: empty username",
			input: dbUserRevokeParams{
				DBName:     "testdb",
				DBUserName: "",
				GrantLevel: "rw",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: username starts with digit",
			input: dbUserRevokeParams{
				DBName:     "testdb",
				DBUserName: "1user",
				GrantLevel: "rw",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: grant level empty",
			input: dbUserRevokeParams{
				DBName:     "testdb",
				DBUserName: "testuser",
				GrantLevel: "",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: grant level not rw or ro and no privileges",
			input: dbUserRevokeParams{
				DBName:     "testdb",
				DBUserName: "testuser",
				GrantLevel: "invalid",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: privileges with invalid token",
			input: dbUserRevokeParams{
				DBName:     "testdb",
				DBUserName: "testuser",
				Privileges: []string{"INVALID"},
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, _ := json.Marshal(tt.input)

			_, err := dbUserRevokeHandler(context.Background(), params)

			if (err != nil) != tt.wantError {
				t.Errorf("dbUserRevokeHandler: expected error = %v, got %v", tt.wantError, err)
			}

			if tt.wantError && tt.wantCode != "" {
				var ae *agentwire.AgentError
				if !isAgentError(err, &ae) {
					t.Errorf("expected AgentError, got %T", err)
				} else if ae.Code != tt.wantCode {
					t.Errorf("expected code %q, got %q", tt.wantCode, ae.Code)
				}
			}
		})
	}
}

// The panel's database delete sends exactly this payload. The agent must
// accept it and drop every grant, whatever subset the user held.
func TestDBUserRevoke_AcceptsTheDeletePayload(t *testing.T) {
	sqls := grantExecRecorder(t, "", "")
	raw := json.RawMessage(`{"db_name":"alice_shop","db_user_name":"alice_app","privileges":["ALL"]}`)
	if _, err := dbUserRevokeHandler(context.Background(), raw); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	var escaped, plain bool
	for _, sql := range sqls() {
		escaped = escaped || strings.Contains(sql, "REVOKE ALL PRIVILEGES ON `alice\\_shop`.* FROM 'alice_app'@'localhost'")
		plain = plain || strings.Contains(sql, "REVOKE ALL PRIVILEGES ON `alice_shop`.* FROM 'alice_app'@'localhost'")
	}
	if !escaped || !plain {
		t.Fatalf("revokes = %v, want REVOKE ALL PRIVILEGES on both name forms", sqls())
	}
}

// The old delete payload (no privileges, no grant_level) stays refused. This
// pins the agent rule that the panel-side delete test relies on.
func TestDBUserRevoke_RefusesAPayloadWithoutPrivileges(t *testing.T) {
	sqls := grantExecRecorder(t, "", "")
	raw := json.RawMessage(`{"db_name":"alice_shop","db_user_name":"alice_app"}`)
	_, err := dbUserRevokeHandler(context.Background(), raw)
	var ae *agentwire.AgentError
	if !isAgentError(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
		t.Fatalf("err = %v, want an invalid-argument agent error", err)
	}
	if len(sqls()) != 0 {
		t.Fatalf("no SQL may run, got %v", sqls())
	}
}
