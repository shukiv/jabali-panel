package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/user"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func setTenantGuardUID(t *testing.T, uid uint32) {
	t.Helper()
	setTenantGuardLookup(t, func(context.Context, string) (uint32, error) { return uid, nil })
}

func setTenantGuardLookup(t *testing.T, lookup func(context.Context, string) (uint32, error)) {
	t.Helper()
	defs := t.TempDir() + "/login.defs"
	if err := os.WriteFile(defs, []byte("UID_MIN 1000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldLookup, oldPath := currentOwnedUID, loginDefsPath
	currentOwnedUID, loginDefsPath = lookup, defs
	t.Cleanup(func() { currentOwnedUID, loginDefsPath = oldLookup, oldPath })
}

func TestRequireTenantAccount(t *testing.T) {
	tests := []struct {
		name     string
		username string
		expected *uint32
		uid      uint32
		wantErr  bool
	}{
		{name: "reserved", username: "root", uid: 0, wantErr: true},
		{name: "system uid", username: "service-user", uid: 999, wantErr: true},
		{name: "uid mismatch", username: "tenant", expected: uint32Pointer(1002), uid: 1001, wantErr: true},
		{name: "matching tenant", username: "tenant", expected: uint32Pointer(1001), uid: 1001},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setTenantGuardLookup(t, func(context.Context, string) (uint32, error) { return tt.uid, nil })
			err := requireTenantAccount(context.Background(), tt.username, tt.expected)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr=%t", err, tt.wantErr)
			}
			if err != nil && err.Code != agentwire.CodeFailedPrecondition {
				t.Fatalf("error code = %q, want %q", err.Code, agentwire.CodeFailedPrecondition)
			}
		})
	}
}

func TestSSHVerbsRejectUnownedAccounts(t *testing.T) {
	tests := []struct {
		name    string
		handler func(context.Context, json.RawMessage) (any, error)
		params  func(string, *uint32) any
	}{
		{"set_shell", sshUserSetShellHandler, func(name string, uid *uint32) any {
			return map[string]any{"username": name, "shell": sshTenantShell, "expected_uid": uid}
		}},
		{"home_chown", sshUserHomeChownHandler, func(name string, uid *uint32) any {
			return map[string]any{"username": name, "mode": "sftp", "expected_uid": uid}
		}},
		{"join_sftp_group", sshUserJoinSFTPGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"leave_sftp_group", sshUserLeaveSFTPGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"join_sandbox_group", sshUserJoinSandboxGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"leave_sandbox_group", sshUserLeaveSandboxGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"join_suspended_group", sshUserJoinSuspendedGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"leave_suspended_group", sshUserLeaveSuspendedGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"join_forward_group", sshUserJoinForwardGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"leave_forward_group", sshUserLeaveForwardGroupHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
		{"write_nspawn_pin", sshUserWriteNspawnPinHandler, func(name string, uid *uint32) any {
			return map[string]any{"username": name, "image": "stable", "expected_uid": uid}
		}},
		{"authorized_keys_write", sshAuthorizedKeysWriteHandler, func(name string, uid *uint32) any {
			return map[string]any{"username": name, "keys": []string{}, "expected_uid": uid}
		}},
		{"authorized_keys_delete", sshAuthorizedKeysDeleteHandler, func(name string, uid *uint32) any { return map[string]any{"username": name, "expected_uid": uid} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempHome := t.TempDir()
			oldLookup := lookupAuthorizedKeysUser
			lookupAuthorizedKeysUser = func(name string) (*user.User, error) {
				return &user.User{Username: name, Uid: "1001", Gid: "1001", HomeDir: tempHome}, nil
			}
			t.Cleanup(func() { lookupAuthorizedKeysUser = oldLookup })
			cases := []struct {
				name, username string
				uid            uint32
				expected       *uint32
			}{
				{name: "reserved", username: "root", uid: 0},
				{name: "system uid", username: "tenant", uid: 999},
				{name: "uid mismatch", username: "tenant", uid: 1001, expected: uint32Pointer(1002)},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					setTenantGuardLookup(t, func(context.Context, string) (uint32, error) { return tc.uid, nil })
					payload, err := json.Marshal(tt.params(tc.username, tc.expected))
					if err != nil {
						t.Fatal(err)
					}
					_, err = tt.handler(context.Background(), payload)
					ae, ok := err.(*agentwire.AgentError)
					if !ok || ae.Code != agentwire.CodeFailedPrecondition {
						t.Fatalf("got %v, want failed_precondition", err)
					}
				})
			}
		})
	}
}

func uint32Pointer(v uint32) *uint32 { return &v }
