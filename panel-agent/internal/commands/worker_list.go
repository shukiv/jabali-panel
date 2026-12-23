package commands

import (
	"context"
	"encoding/json"
	"fmt"
)

type workerUserParams struct {
	Username string `json:"username"`
}

type workerListResponse struct {
	JobIDs []string `json:"job_ids"`
}

// workerListHandler returns the job ids of an account's worker units, for
// the panel's orphan sweep.
func workerListHandler(_ context.Context, params json.RawMessage) (any, error) {
	var p workerUserParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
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
