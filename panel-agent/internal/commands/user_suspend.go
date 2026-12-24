package commands

// user.suspend / user.unsuspend — OS-side complement to the panel
// suspend cascade. Suspend adds the user to jabali-suspended (sshd's
// DenyGroups in /etc/ssh/sshd_config.d/00-jabali-suspended.conf refuses
// every login, keys and SFTP included), runs `usermod -L` so password auth
// and su are rejected as well, and ends the user's open sessions. The user
// stays in jabali-sftp: its SFTP-only limits stay in force while suspended
// and the reconciler owns that group. Unsuspend reverses the group and the
// lock.
//
// Idempotent: both handlers tolerate the target user already being
// in the desired state.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
)

// sftpGroupName lives in ssh_user_join_sftp_group.go.

type userSuspendParams struct {
	Username string `json:"username"`
}

type userSuspendResponse struct {
	Username              string `json:"username"`
	SuspendedGroupAdded   bool   `json:"suspended_group_added,omitempty"`
	PasswordLocked        bool   `json:"password_locked,omitempty"`
	SessionsTerminated    bool   `json:"sessions_terminated,omitempty"`
	SuspendedGroupRemoved bool   `json:"suspended_group_removed,omitempty"`
	PasswordUnlocked      bool   `json:"password_unlocked,omitempty"`
	Note                  string `json:"note,omitempty"`
}

func userSuspendHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p userSuspendParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}
	if !looksLikeUnixUsername(p.Username) {
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInvalidArgument, Message: "invalid username",
		}
	}
	// Never the host's own accounts: DenyGroups would lock root out.
	if accountguard.IsReservedAccount(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "reserved account"}
	}
	resp := &userSuspendResponse{Username: p.Username}

	// 1. Join jabali-suspended: sshd refuses members of it.
	if aerr := addToSuspendedGroup(ctx, p.Username); aerr != nil {
		return nil, aerr
	}
	resp.SuspendedGroupAdded = true

	// 2. usermod -L locks the password (prefixes shadow hash with !).
	// Reversible via -U on unsuspend. Idempotent: locking a locked
	// account is a no-op.
	cmd := execCommandContext(ctx, "usermod", "-L", p.Username)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("usermod -L %s: %v (stderr: %s)", p.Username, err, stderr.String()),
		}
	}
	resp.PasswordLocked = true

	// 3. End open sessions (best-effort): sshd only checks DenyGroups at
	// login, so a live session would otherwise outlast the suspension.
	cmd = execCommandContext(ctx, "loginctl", "terminate-user", p.Username)
	stderr.Reset()
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if !loginctlNotLoggedIn(stderr.String()) {
			resp.Note = fmt.Sprintf("loginctl terminate-user %s: %v (stderr: %s)", p.Username, err, stderr.String())
		}
	} else {
		resp.SessionsTerminated = true
	}
	return resp, nil
}

func userUnsuspendHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p userSuspendParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}
	if !looksLikeUnixUsername(p.Username) {
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInvalidArgument, Message: "invalid username",
		}
	}
	resp := &userSuspendResponse{Username: p.Username}

	// 1. Leave jabali-suspended. jabali-sftp is left alone: the
	// reconciler owns it from the package.
	if aerr := removeFromSuspendedGroup(ctx, p.Username); aerr != nil {
		return nil, aerr
	}
	resp.SuspendedGroupRemoved = true

	var stderr bytes.Buffer
	// 2. usermod -U unlocks (strips the leading !).
	cmd := execCommandContext(ctx, "usermod", "-U", p.Username)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("usermod -U %s: %v (stderr: %s)", p.Username, err, stderr.String()),
		}
	}
	resp.PasswordUnlocked = true
	return resp, nil
}

// loginctlNotLoggedIn reports loginctl's "nothing to terminate" failures.
func loginctlNotLoggedIn(stderr string) bool {
	s := strings.ToLower(stderr)
	for _, m := range []string{"not logged in", "no session", "no such user", "not loaded"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func init() {
	Default.Register("user.suspend", userSuspendHandler)
	Default.Register("user.unsuspend", userUnsuspendHandler)
}
