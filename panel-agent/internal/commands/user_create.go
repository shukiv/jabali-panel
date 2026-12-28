package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
)

// userCreateParams is the input shape for user.create.
type userCreateParams struct {
	Username string `json:"username"`
	HomeDir  string `json:"home_dir"`
	Shell    string `json:"shell"`
	Password string `json:"password"`
}

// userCreateResponse is the output shape for user.create.
type userCreateResponse struct {
	Username string `json:"username"`
	UID      int    `json:"uid"`
	HomeDir  string `json:"home_dir"`
}

// checkNewOSAccountName is the one name rule for every agent door that runs
// useradd for a hosting account: the name must not be a reserved server
// account, and useradd gives the account a private group of the same name, so
// a name that is already a group (a package or install step made it) must not
// be reused.
func checkNewOSAccountName(ctx context.Context, name string) *agentwire.AgentError {
	if aerr := checkNotReservedAccountName(name); aerr != nil {
		return aerr
	}
	if _, exists := existingGroupGID(ctx, name); exists {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "the name is used by a server group"}
	}
	return nil
}

func checkNotReservedAccountName(name string) *agentwire.AgentError {
	if accountguard.IsReservedNewAccountName(name) {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("the name %q is reserved for a server account", name)}
	}
	return nil
}

// existingGroupGID returns the gid of the group called name, if there is one.
func existingGroupGID(ctx context.Context, name string) (gid string, exists bool) {
	out, err := execCommandContext(ctx, "getent", "group", name).Output()
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return "", false
	}
	if f := strings.Split(strings.TrimSpace(string(out)), ":"); len(f) >= 3 {
		gid = f[2]
	}
	return gid, true
}

// usernameRegex validates POSIX username format.
var usernameRegex = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

func userCreateHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p userCreateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate username format.
	if !usernameRegex.MatchString(p.Username) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid username %q: must match ^[a-z_][a-z0-9_-]{0,31}$", p.Username),
		}
	}

	if agentwire.ReservedPoolSuffix(p.Username) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid username %q: this name is reserved: it ends like a PHP pool name", p.Username),
		}
	}

	// A hosting user's home is /home/<username> and its login shell is the
	// SSH sandbox wrapper; the panel creates no other kind of account.
	if p.HomeDir != "/home/"+p.Username {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid home_dir %q: must be /home/%s", p.HomeDir, p.Username),
		}
	}
	if p.Shell != sshTenantShell {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid shell %q: must be %s", p.Shell, sshTenantShell),
		}
	}

	// Check if user already exists.
	checkCmd := execCommandContext(ctx, "id", p.Username)
	if err := checkCmd.Run(); err == nil {
		// User exists.
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeAlreadyExists,
			Message: fmt.Sprintf("user %q already exists", p.Username),
		}
	}
	if aerr := checkNewOSAccountName(ctx, p.Username); aerr != nil {
		return nil, aerr
	}

	if p.Password != "" {
		if aerr := checkChpasswdInput(p.Username, p.Password, false); aerr != nil {
			return nil, aerr
		}
	}

	// GH #2878: a worker unit left by an earlier account of this name (a
	// delete or rename that failed half-way) must never run as the new one,
	// so the account is not created while one cannot be removed. After the
	// checks above, so a create call for a live account removes nothing.
	if err := removeUserWorkerUnitsStrict(ctx, p.Username); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("clear old worker units: %v", err)}
	}

	// Create user with home directory.
	// #430: tenants are NOT added to the shared www-data group — that membership
	// let one tenant read another's group-www-data docroot files. nginx reaches
	// docroots via the setgid-www-data docroot group + the per-user FPM socket via
	// a root ACL (fpm-post-start), neither of which needs tenant membership.
	createCmd := execCommandContext(ctx, "useradd",
		"--create-home",
		"--home-dir", p.HomeDir,
		"--shell", p.Shell,
		p.Username,
	)
	if err := createCmd.Run(); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("useradd failed: %v", err),
		}
	}

	// Set password if provided.
	if p.Password != "" {
		if aerr := runChpasswd(ctx, p.Username, p.Password, false); aerr != nil {
			return nil, aerr
		}
	}

	// Chown home to <user>:www-data so nginx (running as www-data) can
	// read the docroot via group perms. Tenants stay isolated: other
	// regular users can't read /home/<user>.
	chownCmd := execCommandContext(ctx, "chown", p.Username+":www-data", p.HomeDir)
	if err := chownCmd.Run(); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("chown failed: %v", err),
		}
	}

	// 0750: owner (user) rwx, group (www-data) rx, others nothing.
	chmodCmd := execCommandContext(ctx, "chmod", "0750", p.HomeDir)
	if err := chmodCmd.Run(); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("chmod failed: %v", err),
		}
	}

	// Get UID.
	idCmd := execCommandContext(ctx, "id", "-u", p.Username)
	uidOutput, err := idCmd.Output()
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to get UID: %v", err),
		}
	}

	uid, err := strconv.Atoi(strings.TrimSpace(string(uidOutput)))
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to parse UID: %v", err),
		}
	}

	// Provision the per-user slice and FPM drop-ins.
	sliceParams, _ := json.Marshal(map[string]string{"username": p.Username}) // GH #694: Marshal, not string-concat
	_, sliceErr := userSliceEnsureHandler(ctx, sliceParams)
	if sliceErr != nil {
		// Rollback the user creation to avoid leaving a user without isolation.
		rollbackCmd := execCommandContext(ctx, "userdel", "--remove", p.Username)
		if err := rollbackCmd.Run(); err != nil {
			slog.ErrorContext(ctx, "failed to rollback useradd after slice-ensure failure",
				"username", p.Username, "rollback_err", err)
		}
		var ae *agentwire.AgentError
		if ok := errors.As(sliceErr, &ae); ok {
			slog.InfoContext(ctx, "rolled back user creation due to slice provisioning failure",
				"username", p.Username, "slice_error", ae.Message)
		} else {
			slog.InfoContext(ctx, "rolled back user creation due to slice provisioning failure",
				"username", p.Username, "slice_error", sliceErr.Error())
		}
		return nil, sliceErr
	}
	slog.InfoContext(ctx, "user slice provisioned successfully", "username", p.Username, "uid", uid)

	return userCreateResponse{
		Username: p.Username,
		UID:      uid,
		HomeDir:  p.HomeDir,
	}, nil
}

func init() {
	Default.Register("user.create", userCreateHandler)
}
