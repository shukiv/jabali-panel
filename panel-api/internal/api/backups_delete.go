package api

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/destlock"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2998: no delete path runs restic or calls the agent. A delete marks the
// backup's row delete_pending and answers 202; the backupdeleter worker
// forgets the snapshots in the background and then drops the row.

// maxBulkDeleteIDs bounds one bulk-delete request.
const maxBulkDeleteIDs = 500

// errBackupDeleting is the 409 code for a backup that is being deleted, or a
// destination whose backups are being deleted.
const errBackupDeleting = "backup_deleting"

// deleteCounts is the outcome of marking a set of backups.
type deleteCounts struct {
	Queued         int `json:"queued"`
	SkippedRunning int `json:"skipped_running"`
	AlreadyPending int `json:"already_pending"`
}

func (d deleteCounts) body() gin.H {
	return gin.H{"status": "ok", "queued": d.Queued, "skipped_running": d.SkippedRunning, "already_pending": d.AlreadyPending}
}

// markBackupsForDelete sorts rows into skipped (queued or running), already
// pending and new, drops restore rows at once (they own no snapshot) and marks
// the rest in one statement. A row that changed state since it was read is
// counted as skipped.
func markBackupsForDelete(ctx context.Context, jobs repository.BackupJobRepository, rows []models.BackupJob, by string) (deleteCounts, error) {
	var out deleteCounts
	seen := make(map[string]bool, len(rows))
	var mark []string
	for i := range rows {
		j := &rows[i]
		if seen[j.ID] {
			continue
		}
		seen[j.ID] = true
		switch {
		case j.Status == models.BackupJobStatusRunning || j.Status == models.BackupJobStatusQueued:
			out.SkippedRunning++
		case j.DeletePending():
			out.AlreadyPending++
		case isRestoreKind(j.Kind):
			if err := jobs.Delete(ctx, j.ID); err != nil {
				return out, err
			}
			out.Queued++
		default:
			mark = append(mark, j.ID)
		}
	}
	n, err := jobs.MarkDeletePending(ctx, mark, by, time.Now().UTC())
	if err != nil {
		return out, err
	}
	out.Queued += int(n)
	out.SkippedRunning += len(mark) - int(n)
	return out, nil
}

// callerID is the signed-in user's id, "" without claims.
func callerID(c *gin.Context) string {
	if cl := ginctx.Claims(c); cl != nil {
		return cl.UserID
	}
	return ""
}

// respondDeleteSingle marks one backup and answers 202 {"status":"deleting"}.
// A queued or running backup is refused: cancel it first.
func respondDeleteSingle(c *gin.Context, jobs repository.BackupJobRepository, job *models.BackupJob) {
	if job.Status == models.BackupJobStatusRunning || job.Status == models.BackupJobStatusQueued {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "error": "job_running"})
		return
	}
	if _, err := markBackupsForDelete(c.Request.Context(), jobs, []models.BackupJob{*job}, callerID(c)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_delete"})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "deleting"})
}

type bulkDeleteRequest struct {
	JobIDs []string `json:"job_ids"`
}

// bindBulkDelete reads and validates a bulk-delete body: 1..500 ULIDs,
// duplicates collapsed. It writes the 400 itself.
func bindBulkDelete(c *gin.Context) ([]string, bool) {
	var req bulkDeleteRequest
	if err := c.ShouldBindJSON(&req); err != nil || len(req.JobIDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "job_ids_required"})
		return nil, false
	}
	if len(req.JobIDs) > maxBulkDeleteIDs {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "too_many_ids"})
		return nil, false
	}
	seen := make(map[string]bool, len(req.JobIDs))
	out := make([]string, 0, len(req.JobIDs))
	for _, id := range req.JobIDs {
		if !ids.IsValidULID(id) {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "error": "invalid_job_id"})
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, true
}

// bulkDelete is POST /admin/backups/bulk-delete.
func (h *backupHandler) bulkDelete(c *gin.Context) {
	idList, ok := bindBulkDelete(c)
	if !ok {
		return
	}
	rows, err := h.cfg.Jobs.ListByIDs(c.Request.Context(), idList)
	if err != nil {
		h.cfg.logErr("bulk delete: list jobs", err)
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_list"})
		return
	}
	counts, err := markBackupsForDelete(c.Request.Context(), h.cfg.Jobs, rows, callerID(c))
	if err != nil {
		h.cfg.logErr("bulk delete: mark", err)
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_delete"})
		return
	}
	c.JSON(http.StatusAccepted, counts.body())
}

// bulkDelete is POST /me/backups/bulk-delete. One id that is not the caller's,
// or does not exist, answers 404 for the whole request and marks nothing.
func (h *meBackupHandler) bulkDelete(c *gin.Context) {
	uid := callerID(c)
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"status": "error", "error": "unauthenticated"})
		return
	}
	idList, ok := bindBulkDelete(c)
	if !ok {
		return
	}
	rows, err := h.cfg.Jobs.ListByIDs(c.Request.Context(), idList)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_list"})
		return
	}
	if len(rows) != len(idList) {
		c.JSON(http.StatusNotFound, gin.H{"status": "error", "error": "not_found"})
		return
	}
	for i := range rows {
		if rows[i].UserID != uid {
			c.JSON(http.StatusNotFound, gin.H{"status": "error", "error": "not_found"})
			return
		}
	}
	counts, err := markBackupsForDelete(c.Request.Context(), h.cfg.Jobs, rows, uid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "db_delete"})
		return
	}
	c.JSON(http.StatusAccepted, counts.body())
}

// destKeyOf is a job's destination key for destlock: "" is the default local repo.
func destKeyOf(id *string) string {
	if id == nil {
		return ""
	}
	return *id
}

// beginRestic registers a restic user on the destination. When the destination
// is being deleted from it answers 409 backup_deleting and returns ok=false.
// The caller releases when its work is visible as a running job, or has ended.
func beginRestic(c *gin.Context, destID *string) (release func(), ok bool) {
	rel, err := destlock.Shared.Begin(destKeyOf(destID))
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "error": errBackupDeleting})
		return nil, false
	}
	return rel, true
}

// refusePendingDelete answers 409 backup_deleting for a job that is waiting to
// be deleted and reports whether it did.
func refusePendingDelete(c *gin.Context, job *models.BackupJob) bool {
	if job != nil && job.DeletePending() {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "error": errBackupDeleting})
		return true
	}
	return false
}
