package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"golang.org/x/sys/unix"
)

// cronRemoveParams is the input for cron.remove command.
type cronRemoveParams struct {
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	JobID     string `json:"job_id"`
	RunAsRoot bool   `json:"run_as_root,omitempty"`
}

// cronRemoveResponse is the output from cron.remove.
type cronRemoveResponse struct {
	NoChange bool `json:"no_change,omitempty"`
}

func cronRemoveHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p cronRemoveParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	if p.Username == "" {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "username required",
		}
	}
	if !ulidRE.MatchString(p.JobID) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "job_id must be a 26-char ULID",
		}
	}
	if p.JobID == "" {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "job_id required",
		}
	}

	if p.RunAsRoot {
		return removeRootCron(ctx, p)
	}

	if !usernameRe.MatchString(p.Username) || p.Username == "root" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}

	servicePath := filepath.Join(rootCronUnitDir, fmt.Sprintf("jabali-cron-%s.service", p.JobID))
	timerPath := filepath.Join(rootCronUnitDir, fmt.Sprintf("jabali-cron-%s.timer", p.JobID))
	timerName := fmt.Sprintf("jabali-cron-%s.timer", p.JobID)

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
	if exists && owner != p.Username {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "job id belongs to another account"}
	}

	legacyUnits := []string{
		filepath.Join(legacyCronUnitsRoot, p.Username, fmt.Sprintf("jabali-cron-%s.service", p.JobID)),
		filepath.Join(legacyCronUnitsRoot, p.Username, timerName),
	}
	homeServicePath := filepath.Join(u.HomeDir, ".config", "systemd", "user", fmt.Sprintf("jabali-cron-%s.service", p.JobID))
	homeTimerPath := filepath.Join(u.HomeDir, ".config", "systemd", "user", timerName)
	homeWantsPath := filepath.Join(u.HomeDir, ".config", "systemd", "user", "timers.target.wants", timerName)

	inSystem := fileExists(servicePath) || fileExists(timerPath)
	inLegacy := fileExists(legacyUnits[0]) || fileExists(legacyUnits[1])
	inHome := lstatExists(homeServicePath) || lstatExists(homeTimerPath) || lstatExists(homeWantsPath)

	if !inSystem && !inLegacy && !inHome {
		return removeOrphanCronEnv(p.JobID)
	}

	if ruErr := removeCronUnit(ctx, p.JobID, false); ruErr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: ruErr.Error()}
	}

	for _, path := range legacyUnits {
		_ = os.Remove(path)
	}
	if deleteLegacyCronUnits(u.HomeDir, p.JobID) {
		stopLegacyUserManager(ctx, u)
	}

	return &cronRemoveResponse{}, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func lstatExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func init() {
	Default.Register("cron.remove", cronRemoveHandler)
}

// removeRootCron disables + removes the system-scoped systemd timer
// for a root cron.
func removeRootCron(ctx context.Context, p cronRemoveParams) (any, error) {
	servicePath := filepath.Join(rootCronUnitDir, fmt.Sprintf("jabali-cron-%s.service", p.JobID))
	timerPath := filepath.Join(rootCronUnitDir, fmt.Sprintf("jabali-cron-%s.timer", p.JobID))
	if !fileExists(servicePath) && !fileExists(timerPath) {
		return removeOrphanCronEnv(p.JobID)
	}

	if owner, exists, oerr := tenantCronUnitOwner(p.JobID); oerr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read unit: %v", oerr)}
	} else if exists && owner != "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "job id belongs to a tenant account"}
	}

	_ = execCommandContext(ctx, "systemctl", "disable", "--now", fmt.Sprintf("jabali-cron-%s.timer", p.JobID)).Run()
	_ = os.Remove(servicePath)
	_ = os.Remove(timerPath)
	_, err := removeCronEnv(p.JobID)
	_ = execCommandContext(ctx, "systemctl", "daemon-reload").Run()
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	return &cronRemoveResponse{}, nil
}

// A partial apply can leave just the spec. No manager reload is needed.
func removeOrphanCronEnv(jobID string) (any, error) {
	removed, err := removeCronEnv(jobID)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	return &cronRemoveResponse{NoChange: !removed}, nil
}

// Open the directory without following symlinks, even during account cleanup.
func removeCronEnv(jobID string) (bool, error) {
	fd, err := unixOpenatDirectory(unix.AT_FDCWD, cronEnvDir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open cron directory: %w", err)
	}
	defer unix.Close(fd)
	err = unix.Unlinkat(fd, jobID+".env", 0)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("remove cron spec: %w", err)
	}
	return true, nil
}
