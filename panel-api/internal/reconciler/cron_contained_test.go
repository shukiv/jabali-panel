package reconciler

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// cronContainments lists fixed rows, or fails.
type cronContainments struct {
	repository.AccountContainmentRepository
	rows []models.AccountContainment
	err  error
}

func (c cronContainments) ListAll(context.Context) ([]models.AccountContainment, error) {
	return c.rows, c.err
}

func containedCronFixture(t *testing.T, containments cronContainments) (*cronParamsAgent, []*models.CronJob) {
	t.Helper()
	aliceJob := &models.CronJob{ID: "01JR00TJ0B0000000000CONT01", UserID: "u-alice", Enabled: true, Command: "php /home/alice/public_html/cron.php"}
	bobJob := &models.CronJob{ID: "01JR00TJ0B0000000000CONT02", UserID: "u-bob", Enabled: true, Command: "php /home/bob/public_html/cron.php"}
	jobs := []*models.CronJob{aliceJob, bobJob}
	byID := map[string]*models.CronJob{aliceJob.ID: aliceJob, bobJob.ID: bobJob}
	ag := &cronParamsAgent{}
	r := newCronSweepReconciler(nil, &fakeCronRepo{listed: jobs, byID: byID},
		cronSweepUser("u-alice", "alice", false), cronSweepUser("u-bob", "bob", false)).
		WithAccountContainments(containments)
	r.agent = ag
	r.reconcileCronJobs(context.Background())
	return ag, jobs
}

func TestReconcileCron_ContainedCronOwnerKeepsNoTimer(t *testing.T) {
	ag, jobs := containedCronFixture(t, cronContainments{rows: []models.AccountContainment{
		{UserID: "u-alice", Cron: true},
		{UserID: "u-bob", Egress: true}, // contained, but not its cron
	}})
	if _, ok := ag.call("cron.remove", jobs[0].ID); !ok {
		t.Error("contained(cron) owner: its timer must be removed")
	}
	if p, ok := ag.call("cron.apply", jobs[0].ID); ok {
		t.Errorf("contained(cron) owner: cron.apply sent: %v", p)
	}
	if _, ok := ag.call("cron.apply", jobs[1].ID); !ok {
		t.Error("an account contained for another effect keeps its cron jobs")
	}
}

func TestReconcileCron_UnreadableContainmentsLeaveThePassAlone(t *testing.T) {
	ag, jobs := containedCronFixture(t, cronContainments{err: errors.New("db down")})
	for _, j := range jobs {
		for _, m := range []string{"cron.apply", "cron.remove"} {
			if _, ok := ag.call(m, j.ID); ok {
				t.Errorf("%s sent for %s while the containments are unreadable", m, j.ID)
			}
		}
	}
}
