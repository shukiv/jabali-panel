package commands

import (
	"context"
	"encoding/json"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type workerRestartResponse struct {
	ActiveState string `json:"active_state"`
}

// workerRestartHandler restarts a worker the host has enabled; a disabled
// one (its package lost SSH, or the account turned it off) is refused.
func workerRestartHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p agentwire.WorkerJobParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if _, err := workerJobAccount(p.JobID, p.Username); err != nil {
		return nil, err
	}
	exists, err := workerOwnerCheck(p.JobID, p.Username)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: "worker not found"}
	}
	name := workerUnitName(p.JobID)
	props, err := cronUnitProps(ctx, systemCronScope(), name, "UnitFileState")
	if err != nil {
		return nil, workerInternal("%v", err)
	}
	if props["UnitFileState"] != "enabled" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "worker is not enabled"}
	}
	// A restart after a crash loop must not be refused by the start limit.
	_ = workerSystemctl(ctx, "reset-failed", name)
	if err := workerSystemctl(ctx, "restart", name); err != nil {
		return nil, workerInternal("%v", err)
	}
	return &workerRestartResponse{ActiveState: workerActiveState(ctx, p.JobID)}, nil
}

func init() {
	Default.Register("worker.restart", workerRestartHandler)
}
