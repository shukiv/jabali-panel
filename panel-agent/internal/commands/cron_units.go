package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

// lookupCronUser resolves a tenant's Linux account for the cron handlers;
// tests swap in an account whose home is a temp dir.
var lookupCronUser = user.Lookup

// legacyCronUnitsRoot is where tenant cron units were written before GH #273
// moved them into the user's systemd search path. Nothing loads units from
// it; cron.remove and cron.list still clean it up.
var legacyCronUnitsRoot = "/etc/jabali-panel/cron-units"

var errUnitNotOwned = errors.New("tenant does not own the cron unit")

// tenantCronUnitOwner returns the User= value of a tenant cron unit's service
// file (rootCronUnitDir/jabali-cron-<jobID>.service). Returns:
//
//	owner — the User= value (empty for root units which have none)
//	exists — true if the service file is a regular file on disk
//	err — the file is a symlink or non-regular, or stat/read failed.
func tenantCronUnitOwner(jobID string) (owner string, exists bool, err error) {
	path := filepath.Join(rootCronUnitDir, "jabali-cron-"+jobID+".service")
	info, lerr := os.Lstat(path)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return "", false, nil
		}
		return "", false, lerr
	}
	if info.Mode()&os.ModeType != 0 {
		return "", false, errors.New("cron service file is not a regular file")
	}
	data, rerr := os.ReadFile(path)
	if rerr != nil {
		return "", false, rerr
	}
	return userLineForUnit(data), true, nil
}

// userLineForUnit extracts the User= value from a systemd service unit's
// content. Root-written files are trusted.
func userLineForUnit(data []byte) string {
	for _, line := range strings.Split(string(data), "\n") {
		if trimmed, ok := strings.CutPrefix(strings.TrimSpace(line), "User="); ok {
			return trimmed
		}
	}
	return ""
}

// removeCronUnit disables and removes a tenant cron job's system units.
// When stopRun is true, the running service (if any) is stopped first.
// A systemctl failure other than "not loaded" still removes the files
// and reloads, then returns the error.
func removeCronUnit(ctx context.Context, jobID string, stopRun bool) error {
	timerName := "jabali-cron-" + jobID + ".timer"
	servicePath := filepath.Join(rootCronUnitDir, "jabali-cron-"+jobID+".service")
	timerPath := filepath.Join(rootCronUnitDir, timerName)

	disableOut, disableErr := execCommandContext(ctx, "systemctl", "disable", "--now", timerName).CombinedOutput()
	if stopRun {
		execCommandContext(ctx, "systemctl", "stop", "jabali-cron-"+jobID+".service").Run()
	}

	_ = os.Remove(servicePath)
	_ = os.Remove(timerPath)
	_, envErr := removeCronEnv(jobID)
	_ = execCommandContext(ctx, "systemctl", "daemon-reload").Run()

	if disableErr != nil && !strings.Contains(string(disableOut), "not loaded") && !strings.Contains(string(disableOut), "does not exist") {
		return fmt.Errorf("systemctl disable %s: %v: %s", timerName, disableErr, disableOut)
	}
	return envErr
}

// removeUserCronUnits stops and removes every tenant cron system unit whose
// User= line matches username.
func removeUserCronUnits(ctx context.Context, username string) {
	entries, err := os.ReadDir(rootCronUnitDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "jabali-cron-") || !strings.HasSuffix(name, ".service") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(rootCronUnitDir, name))
		if err != nil {
			continue
		}
		if userLineForUnit(data) != username {
			continue
		}
		jobID := strings.TrimSuffix(strings.TrimPrefix(name, "jabali-cron-"), ".service")
		if err := removeCronUnit(ctx, jobID, true); err != nil {
			slog.Default().Warn("removeUserCronUnits: removal error", "job_id", jobID, "error", err)
		}
	}
}
