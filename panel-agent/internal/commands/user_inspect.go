package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type userInspectParams struct {
	Username string `json:"username"`
}

type userInspectResponse struct {
	UID    uint32 `json:"uid"`
	Home   string `json:"home"`
	Shell  string `json:"shell"`
	UIDMin uint32 `json:"uid_min"`
}

// userInspect reports ownership evidence for NULL-UID migration candidates.
// It reads id -u only after getent confirms the expected tenant home.
func userInspectHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p userInspectParams
	if err := json.Unmarshal(params, &p); err != nil || !usernameRegex.MatchString(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "a valid username is required"}
	}
	out, err := execCommandContext(ctx, "getent", "passwd", p.Username).Output()
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: fmt.Sprintf("user %q does not exist", p.Username)}
	}
	fields := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(fields) != 7 || fields[0] != p.Username {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "unexpected passwd entry format"}
	}
	if fields[5] != "/home/"+p.Username {
		return userInspectResponse{Home: fields[5], Shell: fields[6], UIDMin: readUIDMin()}, nil
	}
	uidOut, err := execCommandContext(ctx, "id", "-u", p.Username).Output()
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read UID for %q: %v", p.Username, err)}
	}
	uid, err := strconv.ParseUint(strings.TrimSpace(string(uidOut)), 10, 32)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("parse UID for %q: %v", p.Username, err)}
	}
	return userInspectResponse{UID: uint32(uid), Home: fields[5], Shell: fields[6], UIDMin: readUIDMin()}, nil
}

func init() { Default.Register("user.inspect", userInspectHandler) }
