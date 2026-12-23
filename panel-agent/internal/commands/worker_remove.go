package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

type workerJobParams struct {
	JobID    string `json:"job_id"`
	Username string `json:"username"`
}

type workerRemoveResponse struct {
	Removed bool `json:"removed"`
}

// workerRemoveHandler stops and disables a worker, then deletes its unit and
// spec file (those exact names only) and reloads systemd. A unit that is
// already gone is not an error.
func workerRemoveHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p workerJobParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, workerInvalid(fmt.Sprintf("failed to parse params: %v", err))
	}
	if _, err := workerJobAccount(p.JobID, p.Username); err != nil {
		return nil, err
	}
	if _, err := workerOwnerCheck(p.JobID, p.Username); err != nil {
		return nil, err
	}

	name := workerUnitName(p.JobID)
	stopErr := workerSystemctl(ctx, "stop", name)
	disableErr := workerSystemctl(ctx, "disable", name)

	removed := false
	for _, path := range []string{workerUnitPath(p.JobID), workerSpecPath(p.JobID)} {
		switch err := os.Remove(path); {
		case err == nil:
			removed = true
		case !errors.Is(err, os.ErrNotExist):
			return nil, workerInternal("remove %s: %v", path, err)
		}
	}
	if err := workerSystemctl(ctx, "daemon-reload"); err != nil {
		return nil, workerInternal("%v", err)
	}
	for _, err := range []error{stopErr, disableErr} {
		if !workerUnitGone(err) {
			return nil, workerInternal("%v", err)
		}
	}
	return &workerRemoveResponse{Removed: removed}, nil
}

func init() {
	Default.Register("worker.remove", workerRemoveHandler)
}
