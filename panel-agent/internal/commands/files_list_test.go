package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

func TestFilesListHandler(t *testing.T) {
	testUser := currentTestUser(t)

	tests := []struct {
		name      string
		input     filesListParams
		wantError bool
		wantCode  string
	}{
		{
			name: "invalid: empty username",
			input: filesListParams{
				UserID:   "user123",
				Username: "",
				Path:     "/",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: empty path",
			input: filesListParams{
				UserID:   "user123",
				Username: testUser.Username,
				Path:     "",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: path traversal with ..",
			input: filesListParams{
				UserID:   "user123",
				Username: testUser.Username,
				Path:     "../etc/passwd",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: absolute path outside home",
			input: filesListParams{
				UserID:   "user123",
				Username: testUser.Username,
				Path:     "/etc",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: path with null byte",
			input: filesListParams{
				UserID:   "user123",
				Username: testUser.Username,
				Path:     "/file\x00.txt",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
		{
			name: "invalid: path with control character",
			input: filesListParams{
				UserID:   "user123",
				Username: testUser.Username,
				Path:     "/file\x01.txt",
			},
			wantError: true,
			wantCode:  agentwire.CodeInvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, _ := json.Marshal(tt.input)

			_, err := filesListHandler(context.Background(), params)

			if (err != nil) != tt.wantError {
				t.Errorf("filesListHandler: expected error = %v, got %v", tt.wantError, err)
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

func TestFilesListHandlerWithScope_HomeMissingAndEmpty(t *testing.T) {
	root := filepath.Join(t.TempDir(), "home")
	scopeFor := func(context.Context, string, string, bool) (*filesafe.Scope, error) {
		return filesafe.NewScopeForTest("user1", "alice", root), nil
	}
	params, _ := json.Marshal(filesListParams{UserID: "user1", Username: "alice", Path: root})

	_, err := filesListHandlerWithScope(context.Background(), params, scopeFor)
	var agentErr *agentwire.AgentError
	if !isAgentError(err, &agentErr) || agentErr.Code != agentwire.CodeNotFound || !strings.Contains(agentErr.Message, "home_missing") {
		t.Fatalf("missing home error = %#v, want not_found AgentError containing home_missing", err)
	}

	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := filesListHandlerWithScope(context.Background(), params, scopeFor)
	if err != nil {
		t.Fatalf("list empty home: %v", err)
	}
	result, ok := got.(*filesListResponse)
	if !ok || len(result.Entries) != 0 {
		t.Fatalf("empty home result = %#v, want empty filesListResponse", got)
	}
}

func TestFilesListHandlerWithScope_EmptyOwnedDocrootsReturnsInternalError(t *testing.T) {
	root := filepath.Join(t.TempDir(), "home")
	scopeFor := func(context.Context, string, string, bool) (*filesafe.Scope, error) {
		scope := filesafe.NewScopeForTest("user1", "alice", root)
		scope.OwnedDocroots = nil
		return scope, nil
	}
	params, _ := json.Marshal(filesListParams{UserID: "user1", Username: "alice", Path: root})

	_, err := filesListHandlerWithScope(context.Background(), params, scopeFor)
	var agentErr *agentwire.AgentError
	if !isAgentError(err, &agentErr) || agentErr.Code != agentwire.CodeInternal {
		t.Fatalf("empty owned docroots error = %#v, want internal AgentError", err)
	}
}
