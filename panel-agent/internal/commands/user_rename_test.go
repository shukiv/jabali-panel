package commands

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// TestUserRename_ValidatesInput covers the input guards that reject before any
// host mutation (bad/identical names) — the exec-driven happy path is covered by
// the .86 rename drill under JABALI_ALLOW_HOST_MUTATION.
func TestUserRename_ValidatesInput(t *testing.T) {
	cases := []struct {
		name, oldU, newU string
	}{
		{"identical names", "alice", "alice"},
		{"invalid new (spaces)", "alice", "Bad Name"},
		{"invalid new (uppercase)", "alice", "Bob"},
		{"invalid old", "Bad", "bob"},
		{"empty new", "alice", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params, _ := json.Marshal(userRenameParams{OldUsername: tc.oldU, NewUsername: tc.newU, UID: 1001})
			if _, err := userRenameHandler(context.Background(), params); err == nil {
				t.Errorf("expected a validation error for %q -> %q", tc.oldU, tc.newU)
			}
		})
	}
}

// The NEW name must not look like a dedicated PHP master; the OLD name may, so
// such an account can be renamed away (it then fails later, on the host, not here).
func TestUserRename_PoolShapedNames(t *testing.T) {
	shaped := "a-s01hz3x5k7m9n2p4q6r8s0t1v2w"
	params, _ := json.Marshal(userRenameParams{OldUsername: "alice", NewUsername: shaped, UID: 1001})
	_, err := userRenameHandler(context.Background(), params)
	var aerr *agentwire.AgentError
	if !errors.As(err, &aerr) || aerr.Code != agentwire.CodeInvalidArgument {
		t.Fatalf("new pool-shaped name: err=%v, want invalid argument", err)
	}
	params, _ = json.Marshal(userRenameParams{OldUsername: shaped, NewUsername: "bob", UID: 1001})
	_, err = userRenameHandler(context.Background(), params)
	if errors.As(err, &aerr) && aerr.Code == agentwire.CodeInvalidArgument {
		t.Fatalf("old pool-shaped name must be accepted by validation, got %v", err)
	}
}
