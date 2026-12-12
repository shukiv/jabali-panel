package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/hostreserve"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Double-submit guards for the starts that hand privileged work to the agent.
// A second click, a second tab or a retried request must not queue the same
// work twice. In-memory: the panel is one process.
var (
	// backupSubmits serialises the "already queued or running?" check and
	// the insert of a manual backup or restore for one target. The slot is
	// held for the request; the job row is what refuses later submits.
	backupSubmits = hostreserve.NewKeyedSemaphore(1, 0)
	// fullBackupPacks holds a run's slot while its package is being built.
	fullBackupPacks = hostreserve.NewKeyedSemaphore(1, 0)
	// phpInstalls holds a version's slot while it is being installed.
	phpInstalls = hostreserve.NewKeyedSemaphore(1, 0)
	// uploadRestores holds an account's slot (its user id) while a restore
	// from an uploaded archive runs into it. Such a restore has no job row.
	uploadRestores = hostreserve.NewKeyedSemaphore(1, 0)
)

// claimBackupSubmit takes the submit slot for (userID, kind) and refuses when
// userID already has a pending job of kind (HasActiveOfKind), or, for a
// restore, while a restore from an uploaded archive runs into the account
// (uploadRestores). When ok is false
// the response is written. Otherwise the caller calls release once its insert
// is done (a defer in the handler is fine).
func claimBackupSubmit(c *gin.Context, jobs repository.BackupJobRepository, logErr func(string, error, ...any),
	userID, kind, code, detail string) (release func(), ok bool) {
	release, ok = backupSubmits.TryAcquire(kind + ":" + userID)
	if !ok {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "error": code, "detail": detail})
		return nil, false
	}
	active, err := jobs.HasActiveOfKind(c.Request.Context(), userID, kind)
	if err != nil {
		release()
		logErr("check active backup jobs", err, "user_id", userID, "kind", kind)
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "error": "job_check_unavailable", "detail": "could not check for a job already in progress; try again"})
		return nil, false
	}
	if active || (kind == models.BackupJobKindAccountRestore && uploadRestoreRunning(userID)) {
		release()
		c.JSON(http.StatusConflict, gin.H{"status": "error", "error": code, "detail": detail})
		return nil, false
	}
	return release, true
}

// uploadRestoreRunning reports whether a restore from an uploaded archive
// holds userID's slot.
func uploadRestoreRunning(userID string) bool {
	release, ok := uploadRestores.TryAcquire(userID)
	if ok {
		release()
	}
	return !ok
}

// claimUploadRestore refuses a restore from an uploaded archive into the
// account userID, as claimBackupSubmit does a snapshot restore, while another
// restore into it is queued or running: a job of kind account_restore or
// another upload restore. Otherwise it holds the account's upload slot, under
// the submit slot so a snapshot restore can't start in between; the caller
// calls done when the restore ends.
func claimUploadRestore(c *gin.Context, jobs repository.BackupJobRepository, logErr func(string, error, ...any),
	userID, detail string) (done func(), ok bool) {
	release, ok := claimBackupSubmit(c, jobs, logErr, userID, models.BackupJobKindAccountRestore, "restore_in_progress", detail)
	if !ok {
		return nil, false
	}
	defer release()
	if done, ok = uploadRestores.TryAcquire(userID); !ok {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "error": "restore_in_progress", "detail": detail})
		return nil, false
	}
	return done, true
}

// errRestoreBusy is holdUploadRestore's refusal.
var errRestoreBusy = errors.New("a restore into this account is already queued or running")

// holdUploadRestore is claimUploadRestore for a restore with no request of
// its own (each account of a full server restore). It fails while another
// restore into userID is queued or running, or when that can't be checked.
func holdUploadRestore(ctx context.Context, jobs repository.BackupJobRepository, userID string) (done func(), err error) {
	release, ok := backupSubmits.TryAcquire(models.BackupJobKindAccountRestore + ":" + userID)
	if !ok {
		return nil, errRestoreBusy
	}
	defer release()
	active, err := jobs.HasActiveOfKind(ctx, userID, models.BackupJobKindAccountRestore)
	if err != nil {
		return nil, fmt.Errorf("could not check for a restore in progress: %w", err)
	}
	if active {
		return nil, errRestoreBusy
	}
	if done, ok = uploadRestores.TryAcquire(userID); !ok {
		return nil, errRestoreBusy
	}
	return done, nil
}
