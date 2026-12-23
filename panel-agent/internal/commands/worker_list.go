package commands

import (
	"context"
	"encoding/json"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type workerListResponse struct {
	JobIDs []string `json:"job_ids"`
}

type workerListAllResponse struct {
	Units []agentwire.WorkerUnit `json:"units"`
}

// workerListHandler returns the job ids of an account's worker units, or with
// {"all": true} every worker unit and its owner, for the panel's orphan sweep.
func workerListHandler(_ context.Context, params json.RawMessage) (any, error) {
	var p agentwire.WorkerListParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if p.All {
		units, err := listAllWorkerUnits()
		if err != nil {
			return nil, workerInternal("list units: %v", err)
		}
		return &workerListAllResponse{Units: units}, nil
	}
	if _, err := workerAccount(p.Username); err != nil {
		return nil, err
	}
	ids, err := listWorkerJobIDs(p.Username)
	if err != nil {
		return nil, workerInternal("list units: %v", err)
	}
	return &workerListResponse{JobIDs: ids}, nil
}

func init() {
	Default.Register("worker.list", workerListHandler)
}
