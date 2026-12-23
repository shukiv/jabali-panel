package commands

import (
	"context"
	"fmt"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// runChpasswd is the only writer of chpasswd's stdin. chpasswd reads one
// `user:secret` line per account, so a CR, LF or NUL in either field would
// start another record; every such value is refused before anything runs.
// The error text never carries the secret.
func runChpasswd(ctx context.Context, username, secret string, encrypted bool) *agentwire.AgentError {
	if aerr := checkChpasswdInput(username, secret, encrypted); aerr != nil {
		return aerr
	}
	args := []string(nil)
	if encrypted {
		args = []string{"-e"}
	}
	cmd := execCommandContext(ctx, "chpasswd", args...)
	cmd.Stdin = strings.NewReader(username + ":" + secret + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		return &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("chpasswd for %q failed: %v: %s", username, err, strings.TrimSpace(string(out))),
		}
	}
	return nil
}

// checkChpasswdInput is the refusal half of runChpasswd, for a caller that must
// refuse before it changes anything else (user.create runs useradd first).
func checkChpasswdInput(username, secret string, encrypted bool) *agentwire.AgentError {
	if username == "" || strings.ContainsAny(username, ":\r\n\x00") {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "chpasswd: invalid username"}
	}
	if secret == "" || strings.ContainsAny(secret, "\r\n\x00") {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("chpasswd: refusing empty secret or one with line breaks or NUL for %q", username)}
	}
	if encrypted && !validShadowHash(secret) {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("refusing malformed shadow hash for %q", username)}
	}
	return nil
}
