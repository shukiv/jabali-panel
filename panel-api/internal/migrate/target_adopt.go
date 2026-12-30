package migrate

import (
	"context"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ErrTargetIsAdmin, ErrTargetSuspended and ErrTargetContained are why an
// existing account cannot receive an import. ErrTargetContainmentUnreadable
// means the containment could not be read, so nothing is imported.
var (
	ErrTargetIsAdmin   = errors.New("a panel administrator account can't receive a migration")
	ErrTargetSuspended = errors.New("target account is suspended")
	ErrTargetContained = errors.New("the account is under security containment; release the containment before importing into it")

	ErrTargetContainmentUnreadable = errors.New("could not read the account's security containment")
)

// ContainmentGetter reads an account's security containment row.
type ContainmentGetter interface {
	Get(ctx context.Context, userID string) (*models.AccountContainment, error)
}

// CheckImportTarget is ImportableTarget plus the containment rule: an account
// under security containment (a row with any effect) can't receive an import
// either. It fails closed: with no getter, or when the row can't be read, the
// import is refused. The containment is read only once the account itself
// passed ImportableTarget.
func CheckImportTarget(ctx context.Context, conts ContainmentGetter, u *models.User) error {
	if err := ImportableTarget(u); err != nil {
		return err
	}
	if conts == nil {
		return fmt.Errorf("no containment source to check account %s: %w", u.ID, ErrTargetContainmentUnreadable)
	}
	row, err := conts.Get(ctx, u.ID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("read containment of account %s: %w: %w", u.ID, ErrTargetContainmentUnreadable, err)
	}
	if row != nil {
		return ErrTargetContained
	}
	return nil
}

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
