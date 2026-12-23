package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type workerLogsParams struct {
	JobID    string `json:"job_id"`
	Username string `json:"username"`
	Lines    int    `json:"lines"`
}

type workerLogsResponse struct {
	Log string `json:"log"`
}

// workerLogsHandler reads a worker's journal with cron.tail_log's match: the
// trusted _SYSTEMD_UNIT of its processes plus the manager's lines about the
// unit, never the identifier alone (any account can `logger -t` one). A unit
// that is missing or another account's gives an empty log.
func workerLogsHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p workerLogsParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if _, err := workerJobAccount(p.JobID, p.Username); err != nil {
		return nil, err
	}
	if p.Lines < 1 || p.Lines > 500 {
		return nil, workerInvalid("lines must be 1 to 500")
	}
	if owner, exists, err := workerUnitOwner(p.JobID); err != nil || !exists || owner != p.Username {
		return &workerLogsResponse{Log: ""}, nil
	}
	unit := workerUnitName(p.JobID)
	cmd := execCommandContext(ctx, "journalctl",
		"_SYSTEMD_UNIT="+unit, "+", "_PID=1", "UNIT="+unit,
		"-n", strconv.Itoa(p.Lines),
		"-o", "short-iso",
		"--no-pager",
	)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	// No entries yet is not an error: return what there is.
	_ = cmd.Run()
	return &workerLogsResponse{Log: strings.TrimSpace(stripJournalPrefix(stdout.String()))}, nil
}

func init() {
	Default.Register("worker.logs", workerLogsHandler)
}
