// backup.forget — delete backup runs' snapshots from a restic repo (GH #294).
// The caller (panel-api) resolves the destination → repo_url + creds and
// passes job_ids (a lone job_id is a one-element list); we list the exact
// snapshots tagged job-id=<id> for any of them in ONE call (separate --tag
// flags are OR in restic), forget those precise IDs, and prune once (GH #2998). Deterministic
// (never a blind `forget --tag`, which can over-match or need a keep policy)
// and idempotent (no snapshots → success, so the caller can drop the DB row
// even for a backup that never wrote anything).
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

type backupForgetParams struct {
	JobID          string            `json:"job_id"`
	JobIDs         []string          `json:"job_ids,omitempty"`
	UserID         string            `json:"user_id"`
	Kind           string            `json:"kind"` // job-slot lock key (account_backup|system_backup)
	RepoURL        string            `json:"repo_url"`
	CredentialsRef string            `json:"credentials_ref,omitempty"`
	PasswordFile   string            `json:"password_file,omitempty"`
	SFTP           *backupSFTPInputs `json:"sftp,omitempty"`
}

type backupForgetResponse struct {
	JobIDs  []string `json:"job_ids"`
	Removed int      `json:"removed"`
}

// maxForgetJobIDs bounds one backup.forget call.
const maxForgetJobIDs = 500

// forgetJobIDs merges job_id and job_ids into one validated, de-duplicated list.
func forgetJobIDs(p backupForgetParams) ([]string, error) {
	var list []string
	if p.JobID != "" {
		list = append(list, p.JobID)
	}
	list = append(list, p.JobIDs...)
	if len(list) == 0 {
		return nil, bkInvalidArg("job_id or job_ids required")
	}
	if len(list) > maxForgetJobIDs {
		return nil, bkInvalidArg(fmt.Sprintf("at most %d job_ids per call", maxForgetJobIDs))
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, id := range list {
		if !ulidRE.MatchString(id) {
			return nil, bkInvalidArg("job_ids must be 26-char ULIDs")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// forgetResticConfig builds the restic config; a var so tests can inject a
// fake runner.
var forgetResticConfig = bkResticConfigWithPassword

func backupForgetHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p backupForgetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, bkInvalidArg(fmt.Sprintf("parse: %v", err))
	}
	jobIDs, verr := forgetJobIDs(p)
	if verr != nil {
		return nil, verr
	}
	// user_id is the job-slot key. "" is the batched form: backup.create always
	// has a ULID user id, so the ("backup", "", repo) slot belongs to batched
	// forgets alone (one per repository at a time).
	if p.UserID != "" && !ulidRE.MatchString(p.UserID) {
		return nil, bkInvalidArg("user_id must be empty or a 26-char ULID")
	}
	// Empty repo_url -> the agent's default local repo (matches backup.create,
	// which me-backups call with no destination). The lock kind is the literal
	// "backup" string create uses, so forget and create are mutually exclusive
	// on the same user+repo (avoids a restic "repository is already locked").
	if existing, ok := defaultJobSlots.acquire("backup", p.UserID, p.RepoURL, jobIDs[0]); !ok {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeFailedPrecondition,
			Message: fmt.Sprintf("another backup operation (%s) is running on this repository — retry once it finishes", existing),
		}
	}
	defer defaultJobSlots.release("backup", p.UserID, p.RepoURL)

	cfg, cerr := forgetResticConfig(p.RepoURL, p.CredentialsRef, p.PasswordFile, p.SFTP)
	if cerr != nil {
		return nil, bkInternal("restic config", cerr)
	}
	c := backup.New(cfg)

	tags := make([]backup.Tag, 0, len(jobIDs))
	for _, id := range jobIDs {
		tags = append(tags, backup.MakeTag(backup.TagKeyJobID, id))
	}
	snaps, err := c.SnapshotsAnyTag(ctx, tags)
	if err != nil {
		return nil, bkInternal("list snapshots for forget", err)
	}
	if len(snaps) == 0 {
		// Nothing to remove — idempotent success.
		slog.Info("backup.forget done", "jobs", len(jobIDs), "removed", 0)
		return &backupForgetResponse{JobIDs: jobIDs, Removed: 0}, nil
	}
	ids := make([]string, 0, len(snaps))
	for _, s := range snaps {
		ids = append(ids, s.ID)
	}
	if _, err := c.ForgetIDs(ctx, ids, true); err != nil {
		return nil, bkInternal("restic forget", err)
	}
	slog.Info("backup.forget done", "jobs", len(jobIDs), "removed", len(ids))
	return &backupForgetResponse{JobIDs: jobIDs, Removed: len(ids)}, nil
}

func init() {
	Default.Register("backup.forget", backupForgetHandler)
}
