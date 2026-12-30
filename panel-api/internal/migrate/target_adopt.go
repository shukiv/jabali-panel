package migrate

import (
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ErrTargetIsAdmin and ErrTargetSuspended are why an existing account cannot
// receive an import.
var (
	ErrTargetIsAdmin   = errors.New("a panel administrator account can't receive a migration")
	ErrTargetSuspended = errors.New("target account is suspended")
)

// ImportableTarget reports whether an existing account may receive an import:
// not a panel administrator (they host no sites) and not suspended. It holds
// even for an account the job itself created, so a suspended account never
// receives a resumed import. The users model has no separate "being deleted"
// state: deleting a reseller suspends it first, which this check covers.
func ImportableTarget(u *models.User) error {
	if u == nil {
		return errors.New("target account not found")
	}
	if u.IsAdmin {
		return ErrTargetIsAdmin
	}
	if u.Suspended {
		name := u.ID
		if u.Username != nil {
			name = *u.Username
		}
		return fmt.Errorf("account %s is suspended; lift the suspension before importing into it: %w", name, ErrTargetSuspended)
	}
	return nil
}

// TargetCreatedByJob reports whether userID is the account this very job
// created. It rests on the target_user_created fact recorded when the job
// creates the user, never on a name match or on target_user_id alone: both are
// also written for an unrelated account that happens to carry the same name.
func TargetCreatedByJob(job *models.MigrationJob, userID string) bool {
	return job != nil && job.TargetUserCreated && userID != "" &&
		job.TargetUserID != nil && *job.TargetUserID == userID
}

// AcceptExistingTarget is the one rule for an import into an account that
// already exists: it is allowed when this job created it (a re-run or resume),
// or when the admin confirmed it explicitly (adopt).
func AcceptExistingTarget(job *models.MigrationJob, userID string, adopt bool) bool {
	return adopt || TargetCreatedByJob(job, userID)
}
