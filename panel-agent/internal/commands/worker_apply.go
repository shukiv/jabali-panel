package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os/user"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/execspec"
)

// workerApplyParams is worker.apply's input (GH #2878). Env values are
// secrets: never log these params or echo a value in an error.
type workerApplyParams struct {
	JobID             string            `json:"job_id"`
	Username          string            `json:"username"`
	Argv              []string          `json:"argv"`
	Env               map[string]string `json:"env"`
	Workdir           string            `json:"workdir"`
	Restart           string            `json:"restart"`
	RestartSec        int               `json:"restart_sec"`
	MemoryMaxMB       *int              `json:"memory_max_mb"`
	CPUQuotaPct       *int              `json:"cpu_quota_pct"`
	Enabled           bool              `json:"enabled"`
	AllowShellScripts bool              `json:"allow_shell_scripts"`
}

type workerApplyResponse struct {
	Changed     bool   `json:"changed"`
	ActiveState string `json:"active_state"`
}

func workerInvalid(msg string) error {
	return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: msg}
}

func workerInternal(format string, args ...any) error {
	return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf(format, args...)}
}

// workerApplyCheck validates everything in p that needs no host lookup and
// returns the encoded spec.
func workerApplyCheck(p workerApplyParams) (string, error) {
	switch p.Restart {
	case "always", "on-failure", "no":
	default:
		return "", workerInvalid("restart must be always, on-failure or no")
	}
	if p.RestartSec < 1 || p.RestartSec > 3600 {
		return "", workerInvalid("restart_sec must be 1 to 3600")
	}
	if m := p.MemoryMaxMB; m != nil && (*m < 16 || *m > 1048576) {
		return "", workerInvalid("memory_max_mb must be 16 to 1048576")
	}
	if c := p.CPUQuotaPct; c != nil && (*c < 1 || *c > 6400) {
		return "", workerInvalid("cpu_quota_pct must be 1 to 6400")
	}
	// The same checks jabali-ssh-shell --exec-spec runs, against the home it
	// will find in the passwd entry, so the unit never gets a spec it refuses.
	spec := execspec.Spec{V: execspec.Version, Argv: p.Argv, Env: p.Env, Workdir: p.Workdir}
	if err := execspec.Validate(spec, cronHomeForUser(p.Username)); err != nil {
		return "", workerInvalid(fmt.Sprintf("spec: %v", err))
	}
	b64, err := execspec.Encode(spec)
	if err != nil {
		return "", workerInvalid(fmt.Sprintf("spec: %v", err))
	}
	return b64, nil
}

// workerApplyHandler installs or updates a worker: spec file, then unit;
// daemon-reload when either changed. Enabled with shell scripts allowed
// (the package includes SSH): enable it and restart it if it changed, else
// start it if it isn't running. Otherwise disable and stop it, keeping both
// files.
func workerApplyHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p workerApplyParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if !ulidRE.MatchString(p.JobID) {
		return nil, workerInvalid("job_id must be a 26-char ULID")
	}
	if !usernameRe.MatchString(p.Username) || p.Username == "root" {
		return nil, workerInvalid("invalid username")
	}
	b64, err := workerApplyCheck(p)
	if err != nil {
		return nil, err
	}
	u, err := workerAccount(p.Username)
	if err != nil {
		return nil, err
	}
	if _, err := workerOwnerCheck(p.JobID, p.Username); err != nil {
		return nil, err
	}

	group := p.Username
	if grp, err := user.LookupGroupId(u.Gid); err == nil {
		group = grp.Name
	}
	unit := renderWorkerUnit(workerUnitOpts{
		JobID:       p.JobID,
		Username:    p.Username,
		Group:       group,
		SpecPath:    workerSpecPath(p.JobID),
		Restart:     p.Restart,
		RestartSec:  p.RestartSec,
		MemoryMaxMB: p.MemoryMaxMB,
		CPUQuotaPct: p.CPUQuotaPct,
	})

	if err := ensureWorkersDir(); err != nil {
		return nil, workerInternal("workers dir: %v", err)
	}
	specChanged, err := writeWorkerFile(workerSpecPath(p.JobID), workerSpecFile(b64), 0o600)
	if err != nil {
		return nil, workerInternal("write spec: %v", err)
	}
	unitChanged, err := writeWorkerFile(workerUnitPath(p.JobID), []byte(unit), 0o644)
	if err != nil {
		return nil, workerInternal("write unit: %v", err)
	}
	changed := specChanged || unitChanged

	if err := ensurePAMCronConfig(ctx); err != nil {
		return nil, workerInternal("ensure PAM config: %v", err)
	}
	if changed {
		if err := workerSystemctl(ctx, "daemon-reload"); err != nil {
			return nil, workerInternal("%v", err)
		}
	}

	name := workerUnitName(p.JobID)
	if p.Enabled && p.AllowShellScripts {
		if err := workerSystemctl(ctx, "enable", name); err != nil {
			return nil, workerInternal("%v", err)
		}
		if changed {
			// A changed worker starts afresh even after a crash loop hit the
			// start limit, which refuses manual starts too.
			_ = workerSystemctl(ctx, "reset-failed", name)
			if err := workerSystemctl(ctx, "restart", name); err != nil {
				return nil, workerInternal("%v", err)
			}
		} else if st := workerActiveState(ctx, p.JobID); st != "active" && st != "activating" && st != "reloading" {
			if err := workerSystemctl(ctx, "start", name); err != nil {
				return nil, workerInternal("%v", err)
			}
		}
	} else {
		if err := workerSystemctl(ctx, "disable", name); err != nil {
			return nil, workerInternal("%v", err)
		}
		if err := workerSystemctl(ctx, "stop", name); err != nil {
			return nil, workerInternal("%v", err)
		}
	}
	return &workerApplyResponse{Changed: changed, ActiveState: workerActiveState(ctx, p.JobID)}, nil
}

func init() {
	Default.Register("worker.apply", workerApplyHandler)
}
