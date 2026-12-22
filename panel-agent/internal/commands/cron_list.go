package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// cronListParams represents the input to cron.list.
type cronListParams struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Scope    string `json:"scope"`
}

// cronListResponse represents the output from cron.list.
type cronListResponse struct {
	UnitFiles []string `json:"unit_files"` // Job IDs (strip prefix/suffix from filenames)
}

// cronListHandler lists all cron job unit files for a user.
func cronListHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p cronListParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	if p.Scope == "root" {
		entries, err := os.ReadDir(rootCronUnitDir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("failed to read root cron units: %v", err)}
		}
		ids := make([]string, 0)
		for _, entry := range entries {
			if !entry.IsDir() {
				if id := cronTimerJobID(entry.Name()); id != "" {
					ids = append(ids, id)
				}
			}
		}
		sort.Strings(ids)
		return &cronListResponse{UnitFiles: ids}, nil
	}
	if p.Scope != "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "unsupported cron.list scope"}
	}
	// Validate inputs
	if p.Username == "" {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "username required",
		}
	}

	// Tenant cron units live under /etc/systemd/system. Also check the
	// legacy per-user dir for jobs written before this change.
	ids := map[string]bool{}
	entries, err := os.ReadDir(rootCronUnitDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to read root cron units: %v", err),
		}
	}
	for _, e := range entries {
		if id := cronTimerJobID(e.Name()); id != "" && !e.IsDir() {
			if owner, _, _ := tenantCronUnitOwner(id); owner == p.Username {
				ids[id] = true
			}
		}
	}

	legacyDir := filepath.Join(legacyCronUnitsRoot, p.Username)
	entries2, err := os.ReadDir(legacyDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to read cron-units directory: %v", err),
		}
	}
	for _, e := range entries2 {
		if id := cronTimerJobID(e.Name()); id != "" && !e.IsDir() {
			ids[id] = true
		}
	}

	jobIDs := make([]string, 0, len(ids))
	for id := range ids {
		jobIDs = append(jobIDs, id)
	}
	sort.Strings(jobIDs)
	return &cronListResponse{UnitFiles: jobIDs}, nil
}

// cronTimerJobID returns the job id of a "jabali-cron-<id>.timer" file name,
// or "" for any other name. Only ULIDs count: cron.remove refuses anything
// else, so a stray file would otherwise fail the sweep every tick.
func cronTimerJobID(name string) string {
	if !strings.HasPrefix(name, "jabali-cron-") || !strings.HasSuffix(name, ".timer") {
		return ""
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, "jabali-cron-"), ".timer")
	if !ulidRE.MatchString(id) {
		return ""
	}
	return id
}

// serviceUnitBelongsToUser checks whether a service unit file contains a
// User=<name> line matching the given username.
func serviceUnitBelongsToUser(path, username string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(data), "\nUser="+username+"\n")
}

// init registers the cron.list command.
func init() {
	Default.Register("cron.list", cronListHandler)
}
