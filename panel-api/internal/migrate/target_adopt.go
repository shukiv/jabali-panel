package migrate

import "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"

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
