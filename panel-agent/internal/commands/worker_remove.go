package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type workerRemoveResponse struct {
	Removed bool `json:"removed"`
}

// workerRemoveHandler stops and disables a worker, then deletes its unit and
// spec file (those exact names only) and reloads systemd. A unit that is
// already gone is not an error. The owner must be a hosting account, or an
// account that no longer exists whose name the unit file carries.
func workerRemoveHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p agentwire.WorkerJobParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if _, err := workerJobAccount(p.JobID, p.Username); err != nil {
		if !workerUnitOfGoneAccount(p.JobID, p.Username, err) {
			return nil, err
		}
	}
	if _, err := workerOwnerCheck(p.JobID, p.Username); err != nil {
		return nil, err
	}

	removed, err := removeWorkerUnit(ctx, p.JobID)
	if err != nil {
		return nil, workerInternal("%v", err)
	}
	return &workerRemoveResponse{Removed: removed}, nil
}

// workerUnitOfGoneAccount says whether err is only "this account does not
// exist" and the job's unit file names that account in User=. Such a unit is
// what a rename or a delete that failed half-way leaves, and the panel's
// reconciler removes it by its owner's name; any other unit of a missing
// account, and every system account, stays refused.
func workerUnitOfGoneAccount(jobID, username string, err error) bool {
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeNotFound {
		return false
	}
	owner, exists, oerr := workerUnitOwner(jobID)
	return oerr == nil && exists && owner == username
}

func init() {
	Default.Register("worker.remove", workerRemoveHandler)
}
