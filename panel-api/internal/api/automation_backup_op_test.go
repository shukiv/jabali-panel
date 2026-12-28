package api

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2998: the automation system backup must move its job out of "queued":
// the delete worker counts running jobs, and the dispatcher would otherwise
// pick the queued row up and start the backup a second time.

type opJobs struct {
	repository.BackupJobRepository
	mu     sync.Mutex
	status map[string]string
	errMsg map[string]string
}

func (f *opJobs) Create(_ context.Context, j *models.BackupJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[j.ID] = j.Status
	return nil
}

func (f *opJobs) MarkStarted(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[id] = models.BackupJobStatusRunning
	return nil
}

func (f *opJobs) MarkFinished(_ context.Context, id, status, _, _ string, _, _ uint64, _, _ json.RawMessage, errText string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[id] = status
	f.errMsg[id] = errText
	return nil
}

type opDests struct {
	repository.BackupDestinationRepository
}

func (opDests) ListEnabled(context.Context) ([]models.BackupDestination, error) {
	return []models.BackupDestination{{ID: "d1", Kind: models.BackupDestinationKindLocal, Enabled: true, URL: "/srv/d1"}}, nil
}

func runOp(t *testing.T, agentErr error) *opJobs {
	t.Helper()
	jobs := &opJobs{status: map[string]string{}, errMsg: map[string]string{}}
	cfg := AutomationConfig{
		Operations:  &awOps{},
		BackupJobs:  jobs,
		BackupDests: opDests{},
		Agent:       &awAgent{err: agentErr},
	}
	runBackupOperation(cfg, "op1")
	if len(jobs.status) != 1 {
		t.Fatalf("want one job row, got %v", jobs.status)
	}
	return jobs
}

func TestRunBackupOperation_SuccessMarksTheJobRunning(t *testing.T) {
	jobs := runOp(t, nil)
	for id, st := range jobs.status {
		if st != models.BackupJobStatusRunning {
			t.Fatalf("job %s is %q, want running", id, st)
		}
	}
}

func TestRunBackupOperation_AgentErrorMarksTheJobFailed(t *testing.T) {
	jobs := runOp(t, errors.New("agent down"))
	for id, st := range jobs.status {
		if st != models.BackupJobStatusFailed {
			t.Fatalf("job %s is %q, want failed", id, st)
		}
	}
}
