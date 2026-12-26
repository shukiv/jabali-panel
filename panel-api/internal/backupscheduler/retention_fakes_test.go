package backupscheduler

import (
	"context"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// retFakeJobs holds an account's account_backup rows, oldest first, and answers
// the retention queries the way the repository does: failed and cancelled rows
// do not count, queued and running rows count but are never forgotten, and the
// account's newest succeeded backup is never forgotten.
type retFakeJobs struct {
	repository.BackupJobRepository
	rows     []models.BackupJob
	deleted  []string
	created  []models.BackupJob
	pending  bool
	countErr error
}

func retained(j models.BackupJob) bool {
	switch j.Status {
	case models.BackupJobStatusQueued, models.BackupJobStatusRunning,
		models.BackupJobStatusSucceeded, models.BackupJobStatusPartial:
		return true
	}
	return false
}

func finished(j models.BackupJob) bool {
	return j.Status == models.BackupJobStatusSucceeded || j.Status == models.BackupJobStatusPartial
}

func (f *retFakeJobs) CountRetainedForUser(context.Context, string) (int64, error) {
	if f.countErr != nil {
		return 0, f.countErr
	}
	var n int64
	for _, j := range f.rows {
		if retained(j) {
			n++
		}
	}
	return n, nil
}

func (f *retFakeJobs) CountRetainedForSchedule(_ context.Context, _ string, scheduleID string) (int64, error) {
	var n int64
	for _, j := range f.rows {
		if finished(j) && j.ScheduleID != nil && *j.ScheduleID == scheduleID {
			n++
		}
	}
	return n, nil
}

func (f *retFakeJobs) OldestForgettable(_ context.Context, _ string, scheduleID string) (*models.BackupJob, error) {
	newest := -1
	for i, j := range f.rows {
		if j.Status == models.BackupJobStatusSucceeded {
			newest = i
		}
	}
	for i, j := range f.rows {
		if !finished(j) || i == newest {
			continue
		}
		if scheduleID != "" && (j.ScheduleID == nil || *j.ScheduleID != scheduleID) {
			continue
		}
		j := j
		return &j, nil
	}
	return nil, repository.ErrNotFound
}

func (f *retFakeJobs) Delete(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	for i, j := range f.rows {
		if j.ID == id {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			break
		}
	}
	return nil
}

func (f *retFakeJobs) HasPendingForTarget(context.Context, string, string, string) (bool, error) {
	return f.pending, nil
}

func (f *retFakeJobs) Create(_ context.Context, j *models.BackupJob) error {
	f.created = append(f.created, *j)
	f.rows = append(f.rows, *j)
	return nil
}

// job builds a retained account backup of user u1 with the given status.
func job(id, status string) models.BackupJob {
	return models.BackupJob{ID: id, UserID: "u1", Kind: models.BackupJobKindAccountBackup, Status: status}
}

func describe(rows []models.BackupJob) string {
	out := ""
	for _, j := range rows {
		out += fmt.Sprintf("%s(%s) ", j.ID, j.Status)
	}
	return out
}

// OldestAccountBackupForUser and OldestRetainedForSchedule are the repository's
// earlier oldest-first queries, without the newest-succeeded exclusion.
func (f *retFakeJobs) OldestAccountBackupForUser(context.Context, string) (*models.BackupJob, error) {
	for _, j := range f.rows {
		if finished(j) {
			j := j
			return &j, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (f *retFakeJobs) OldestRetainedForSchedule(_ context.Context, _ string, scheduleID string) (*models.BackupJob, error) {
	for _, j := range f.rows {
		if finished(j) && j.ScheduleID != nil && *j.ScheduleID == scheduleID {
			j := j
			return &j, nil
		}
	}
	return nil, repository.ErrNotFound
}
