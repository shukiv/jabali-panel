package reconciler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// An authorized_keys refusal (oversize / not a regular file) repeats on every
// reconcile tick until the tenant fixes the file; it must warn once per user.
func TestSSHKeysRefusalWarnsOncePerUser(t *testing.T) {
	var buf bytes.Buffer
	r := New(nil, nil, nil, slog.New(slog.NewTextHandler(&buf, nil)), Config{})
	refusal := fmt.Errorf("write authorized_keys: %w", &agent.AgentError{
		Code:    agent.CodeFailedPrecondition,
		Message: "authorized_keys /home/u1/.ssh/authorized_keys is too large (over 1048576 bytes)",
	})
	ctx := context.Background()

	r.logSSHKeysUserError(ctx, "u1", "u1", refusal)
	r.logSSHKeysUserError(ctx, "u1", "u1", refusal)
	if n := strings.Count(buf.String(), "per-user error"); n != 1 {
		t.Fatalf("two failing passes for one user logged %d warnings, want 1", n)
	}

	// A different user is still reported.
	r.logSSHKeysUserError(ctx, "u2", "u2", refusal)
	if n := strings.Count(buf.String(), "per-user error"); n != 2 {
		t.Fatalf("second user logged %d total warnings, want 2", n)
	}

	// After a clean pass a new refusal is reported again.
	r.logSSHKeysUserError(ctx, "u1", "u1", nil)
	r.logSSHKeysUserError(ctx, "u1", "u1", refusal)
	if n := strings.Count(buf.String(), "per-user error"); n != 3 {
		t.Fatalf("refusal after recovery logged %d total warnings, want 3", n)
	}

	// Other errors keep warning on every pass.
	other := errors.New("agent unreachable")
	r.logSSHKeysUserError(ctx, "u3", "u3", other)
	r.logSSHKeysUserError(ctx, "u3", "u3", other)
	if n := strings.Count(buf.String(), "per-user error"); n != 5 {
		t.Fatalf("non-refusal errors logged %d total warnings, want 5", n)
	}
}

type akRefusalAgent struct{}

func (akRefusalAgent) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	if method == "ssh.authorized_keys.write" || method == "ssh.authorized_keys.delete" {
		return nil, &agent.AgentError{Code: agent.CodeFailedPrecondition, Message: "authorized_keys /home/alice/.ssh/authorized_keys is too large (over 1048576 bytes)"}
	}
	return nil, nil
}

// Drives the real sweep twice: the refusal is the same on both passes and must
// produce a single warning for the user.
func TestSSHKeysSweepWarnsOnceForRepeatedRefusal(t *testing.T) {
	name := "alice"
	uid := uint32(1001)
	users := &sshGuardUsersRepo{users: []models.User{{ID: "u1", Username: &name, LinuxUID: &uid}}}
	var buf bytes.Buffer
	r := New(nil, users, akRefusalAgent{}, slog.New(slog.NewTextHandler(&buf, nil)), Config{})
	r.WithSSHKeys(homeModeSSHKeysRepo{})

	r.reconcileSSHKeysForAllUsers(context.Background())
	r.reconcileSSHKeysForAllUsers(context.Background())
	if n := strings.Count(buf.String(), "per-user error"); n != 1 {
		t.Fatalf("two sweeps logged %d per-user warnings, want 1\n%s", n, buf.String())
	}
}
