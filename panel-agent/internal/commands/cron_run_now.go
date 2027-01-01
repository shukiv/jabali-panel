package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
)

// cronRunNowParams is the input for cron.run_now command.
type cronRunNowParams struct {
	UserID        string   `json:"user_id"`
	Username      string   `json:"username"`
	JobID         string   `json:"job_id"`
	Command       string   `json:"command"`
	OwnedDocroots []string `json:"owned_docroots"`
	OwnedDomains  []string `json:"owned_domains"`
	// WaitSeconds is how long to wait for the run to end before answering
	// that it is still running (GH #2122). 0 means cronRunNowDefaultWait.
	WaitSeconds int `json:"wait_seconds,omitempty"`
	// RunAsRoot marks an admin's root job (JAB-293): its unit is the system
	// one cron.apply installs under /etc/systemd/system, and Username must be
	// "root".
	RunAsRoot bool `json:"run_as_root,omitempty"`
	// AllowShellScripts: the account's package includes SSH (GH #2290), as on
	// cron.apply.
	AllowShellScripts bool `json:"allow_shell_scripts,omitempty"`
	// AccountSuspended: whether the job's account is suspended. A suspended
	// account's jobs never run, and a caller that does not say is refused,
	// so no door runs one by leaving it out. Both run paths (the job's unit,
	// and runuser for a job with no unit) are behind this check.
	AccountSuspended *bool `json:"account_suspended"`
}

// cronRunNowResponse is the output from cron.run_now.
type cronRunNowResponse struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	// Output is the run's combined stdout and stderr, set instead of Stdout
	// when the run went through the job's unit (the journal keeps one stream).
	Output string `json:"output,omitempty"`
	// Running: the run outlived the wait and carries on in the job's unit. Its
	// output goes to the job's log; Last run is recorded when it ends.
	Running bool `json:"running,omitempty"`
	// AlreadyRunning: the job's unit was already running, so nothing started.
	AlreadyRunning bool `json:"already_running,omitempty"`
}

// cronDenyGroupMember reports whether a tenant account is in the suspend deny
// group. A package var so tests need no real account.
var cronDenyGroupMember = func(ctx context.Context, username string) (bool, *agentwire.AgentError) {
	return isUserInGroup(ctx, username, denyGroupName)
}

// cronRunNowHandler runs a cron job's command ONCE, immediately, in the
// owning user's context.
//
// A tenant job with an installed unit runs through that unit (cronRunViaUnit,
// GH #2122): the handler waits up to wait_seconds and returns the exit code
// and output, or reports that the run is still going and carries on in the
// unit. A root job (run_as_root) runs through its system unit the same way.
// A disabled job (no installed unit) runs the command directly via runuser
// and returns its exit code +
// output, bounded by the call's deadline.
func cronRunNowHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p cronRunNowParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}
	if p.Username == "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "username required"}
	}
	if p.JobID == "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "job_id required"}
	}
	if p.AccountSuspended == nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "account_suspended required"}
	}
	if *p.AccountSuspended {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "the account is suspended: its cron jobs don't run until the suspension is lifted"}
	}
	// The job id names the unit this handler starts; hold it to the ULID shape
	// cron.apply enforces rather than trusting the caller.
	if !ulidRE.MatchString(p.JobID) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "job_id must be a 26-char ULID"}
	}
	if p.Command == "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "command required"}
	}
	if p.RunAsRoot && p.Username != "root" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "a root job runs as root: username must be root"}
	}
	if !p.RunAsRoot && (!usernameRe.MatchString(p.Username) || p.Username == "root") {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}

	// Defense-in-depth: re-validate the command against the user's owned
	// docroots (same gate as cron.apply) before executing it. Never trust
	// the stored command blindly. GH #1435: a job may hold several commands.
	validatedCmds, vErr := cronvalidate.ValidateAnyMultiPolicy(p.Command, p.OwnedDocroots, p.OwnedDomains, cronHomeForUser(p.Username), cronShellPolicy(p.AllowShellScripts, p.RunAsRoot))
	if vErr != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("command failed validation: %v", vErr),
		}
	}

	u, err := lookupCronUser(p.Username)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeNotFound,
			Message: fmt.Sprintf("user %s not found: %v", p.Username, err),
		}
	}

	owner, exists, oerr := tenantCronUnitOwner(p.JobID)
	if oerr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read unit: %v", oerr)}
	}
	if p.RunAsRoot {
		if owner != "" {
			return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "job id belongs to another account"}
		}
	} else if exists && owner != p.Username {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "job id belongs to another account"}
	}

	// A suspension can land after the panel read account_suspended: user.suspend
	// puts the account in the deny group before the cron hold, so a member is
	// suspended whatever the flag said. Checked before both run paths; an
	// unknown membership refuses too.
	if !p.RunAsRoot {
		member, gErr := cronDenyGroupMember(ctx, p.Username)
		if gErr != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("check suspension: %s", gErr.Message)}
		}
		if member {
			return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "the account is suspended: its cron jobs don't run until the suspension is lifted"}
		}
	}

	// Tenant cron jobs run as system units under /etc/systemd/system.
	// The disabled-job direct-run fallback runs as the tenant through
	// runuser below — no user manager or system D-Bus needed.
	scope := systemCronScope()
	resp, handled, rErr := cronRunViaUnit(ctx, scope, p.JobID, cronRunNowWait(ctx, p.WaitSeconds))
	if handled {
		if rErr != nil {
			return nil, rErr
		}
		return resp, nil
	}

	home := u.HomeDir
	if home == "" {
		home = "/home/" + p.Username
	}

	// Disabled job with no systemd unit: run directly with runuser,
	// capped at 5 minutes.
	disabledCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	env := []string{
		"HOME=" + home,
		"USER=" + p.Username,
		"LOGNAME=" + p.Username,
		"PATH=" + home + "/.jabali/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin",
	}

	// Run each command in order, exactly like the Type=oneshot timer: stop at
	// the first non-zero exit and report it, so "Run now" mirrors a scheduled run.
	stdout := &tailWriter{max: runOutputTailMax}
	stderr := &tailWriter{max: runOutputTailMax}
	exitCode := 0
	multi := len(validatedCmds) > 1
	for i, vc := range validatedCmds {
		if multi {
			// Label each step so the operator can see which command ran.
			fmt.Fprintf(stdout, "$ %s\n", strings.Join(vc.Argv, " "))
		}
		// GH #1458: run the command inside the per-user SSH sandbox (matching the
		// scheduled timer), so "Run now" can't shell out of the jail either. Root
		// (admin) crons stay unsandboxed, same as the timer path.
		args := []string{"-u", p.Username, "--"}
		if p.Username != "root" && vc.Kind != cronvalidate.KindHTTPTrigger {
			args = append(args, cronSandboxWrapper, "--exec")
		}
		args = append(args, vc.Argv...)
		// Tenant jobs run in the tenant's slice, so its memory and CPU limits
		// apply; the agent's own cgroup does not carry the job.
		name := "runuser"
		scopeUnit := ""
		if p.Username != "root" {
			// Its own unit, so stopping it below ends whatever the command
			// left running.
			scopeUnit = fmt.Sprintf("jabali-runnow-%s-%d.scope", p.Username, time.Now().UnixNano())
			args = append([]string{
				"--scope", "--quiet", "--collect",
				"--slice=jabali-user-" + p.Username + ".slice",
				"--unit=" + scopeUnit,
				"--description=Jabali cron run-now " + p.JobID,
				"--property=TimeoutStopSec=5",
				"--", runuserBin,
			}, args...)
			name = "systemd-run"
		}
		cmd := execCommandContext(disabledCtx, name, args...)
		cmd.Dir = home
		cmd.Env = env
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		// A child that keeps the output open must not hold Run now past the
		// scope's stop.
		cmd.WaitDelay = 10 * time.Second
		runErr := cmd.Run()
		if scopeUnit != "" {
			stopUnit(scopeUnit)
		}
		if errors.Is(runErr, exec.ErrWaitDelay) {
			runErr = nil
		}
		if runErr != nil {
			if exitErr, ok := runErr.(*exec.ExitError); ok {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = 1
			}
			fmt.Fprintf(stderr, "(stopped: command %d exited %d)\n", i+1, exitCode)
			break
		}
	}

	return &cronRunNowResponse{
		ExitCode: exitCode,
		Stdout:   strings.TrimSpace(stdout.text()),
		Stderr:   strings.TrimSpace(stderr.text()),
	}, nil
}

// runuserBin is absolute because systemd-run looks the program up in the
// environment given to it, which carries the tenant's PATH.
const runuserBin = "/usr/sbin/runuser"

func init() {
	Default.Register("cron.run_now", cronRunNowHandler)
}
