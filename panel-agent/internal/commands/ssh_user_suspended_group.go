package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// ssh.user.join_suspended_group / ssh.user.leave_suspended_group — manage
// membership in jabali-suspended. sshd refuses every login (password, key,
// SFTP) for members of this group (DenyGroups in
// /etc/ssh/sshd_config.d/00-jabali-suspended.conf). The reconciler keeps the
// group in sync with users.suspended.

const suspendedGroupName = "jabali-suspended"

type sshUserSuspendedGroupParams struct {
	Username    string  `json:"username"`
	ExpectedUID *uint32 `json:"expected_uid,omitempty"`
}

type sshUserSuspendedGroupResponse struct {
	Username      string `json:"username"`
	Joined        bool   `json:"joined,omitempty"`
	Left          bool   `json:"left,omitempty"`
	AlreadyMember bool   `json:"already_member,omitempty"`
	NotMember     bool   `json:"not_member,omitempty"`
}

// addToSuspendedGroup creates the group when missing (hosts where install.sh
// has not run yet) and adds the user. Both steps are idempotent.
func addToSuspendedGroup(ctx context.Context, username string) *agentwire.AgentError {
	for _, argv := range [][]string{
		{"groupadd", "-r", "-f", suspendedGroupName},
		{"usermod", "-aG", suspendedGroupName, username},
	} {
		cmd := execCommandContext(ctx, argv[0], argv[1:]...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("%s: %v (stderr: %s)", strings.Join(argv, " "), err, stderr.String()),
			}
		}
	}
	return nil
}

// removeFromSuspendedGroup runs gpasswd -d and treats "not a member" and a
// missing group as already done.
func removeFromSuspendedGroup(ctx context.Context, username string) *agentwire.AgentError {
	cmd := execCommandContext(ctx, "gpasswd", "-d", username, suspendedGroupName)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		if strings.Contains(msg, "not a member") || strings.Contains(msg, "does not exist") {
			return nil
		}
		return &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("gpasswd -d %s %s: %v (stderr: %s)", username, suspendedGroupName, err, msg),
		}
	}
	return nil
}

func sshUserJoinSuspendedGroupHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p sshUserSuspendedGroupParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}
	if !looksLikeUnixUsername(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}
	if aerr := requireTenantAccount(ctx, p.Username, p.ExpectedUID); aerr != nil {
		return nil, aerr
	}
	isMember, gErr := isUserInGroup(ctx, p.Username, suspendedGroupName)
	if gErr != nil {
		return nil, gErr
	}
	if isMember {
		return &sshUserSuspendedGroupResponse{Username: p.Username, AlreadyMember: true}, nil
	}
	if aerr := addToSuspendedGroup(ctx, p.Username); aerr != nil {
		return nil, aerr
	}
	return &sshUserSuspendedGroupResponse{Username: p.Username, Joined: true}, nil
}

func sshUserLeaveSuspendedGroupHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p sshUserSuspendedGroupParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}
	if !looksLikeUnixUsername(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}
	if aerr := requireTenantAccount(ctx, p.Username, p.ExpectedUID); aerr != nil {
		return nil, aerr
	}
	isMember, gErr := isUserInGroup(ctx, p.Username, suspendedGroupName)
	if gErr != nil {
		return nil, gErr
	}
	if !isMember {
		return &sshUserSuspendedGroupResponse{Username: p.Username, NotMember: true}, nil
	}
	if aerr := removeFromSuspendedGroup(ctx, p.Username); aerr != nil {
		return nil, aerr
	}
	return &sshUserSuspendedGroupResponse{Username: p.Username, Left: true}, nil
}

func init() {
	Default.Register("ssh.user.join_suspended_group", sshUserJoinSuspendedGroupHandler)
	Default.Register("ssh.user.leave_suspended_group", sshUserLeaveSuspendedGroupHandler)
}
