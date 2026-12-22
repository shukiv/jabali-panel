package userops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestRewriteHomePrefix(t *testing.T) {
	cases := []struct {
		name    string
		cmd     string
		oldUser string
		newUser string
		want    string
	}{
		{"plain path", "php /home/alice/x.php", "alice", "bob", "php /home/bob/x.php"},
		{"multi-line", "php /home/alice/x.php\npython3 /home/alice/task.py", "alice", "bob", "php /home/bob/x.php\npython3 /home/bob/task.py"},
		{"adjacent matches", "/home/alice /home/alice/y", "alice", "bob", "/home/bob /home/bob/y"},
		{"single quoted", "'/home/alice/x'", "alice", "bob", "'/home/bob/x'"},
		{"equals prefix", "--dir=/home/alice/x", "alice", "bob", "--dir=/home/bob/x"},
		{"exact at end", "/home/alice", "alice", "bob", "/home/bob"},
		{"untouched: username prefix", "/home/alicex/y", "alice", "bob", "/home/alicex/y"},
		{"untouched: longer old name", "/home/alice2/y", "alice", "bob", "/home/alice2/y"},
		{"untouched: different prefix", "/srv/home/alice/y", "alice", "bob", "/srv/home/alice/y"},
		{"untouched: other user", "/home/bob/y", "alice", "bob", "/home/bob/y"},
		{"idempotent second run alice→alice2", "/home/alice2/x", "alice", "alice2", "/home/alice2/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rewriteHomePrefix(tc.cmd, tc.oldUser, tc.newUser)
			if got != tc.want {
				t.Errorf("rewriteHomePrefix(%q, %q, %q) = %q, want %q", tc.cmd, tc.oldUser, tc.newUser, got, tc.want)
			}
		})
	}
}

type renameCron struct {
	repository.CronJobRepository
	jobs      []*models.CronJob
	updated   []string
	updateErr error
	listErr   error
}

func (f *renameCron) ListByUserID(_ context.Context, _ string) ([]*models.CronJob, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.jobs, nil
}

func (f *renameCron) Update(_ context.Context, job *models.CronJob) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	for i, j := range f.jobs {
		if j.ID == job.ID {
			f.jobs[i] = job
		}
	}
	f.updated = append(f.updated, job.ID)
	return nil
}

func TestRenameUser_CronJobsRewritten(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}, storedName: "alice"}
	doms := &renameDomains{}
	ag := &renameAgent{}
	d := Deps{Users: users, Domains: doms, Agent: ag}
	cron := &renameCron{
		jobs: []*models.CronJob{
			{ID: "c1", UserID: "u1", Command: "php /home/alice/x.php", Schedule: "* * * * *", Enabled: true},
			{ID: "c2", UserID: "u1", Command: "python3 /home/alice/task.py", Schedule: "0 0 * * *", Enabled: true},
			{ID: "c3", UserID: "u1", Command: "echo hello", Schedule: "* * * * *", Enabled: false},
		},
	}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}, CronJobs: cron}

	target := baseTarget()
	if err := RenameUser(context.Background(), d, rd, target, "bob"); err != nil {
		t.Fatalf("rename: %v", err)
	}

	if len(cron.updated) != 2 {
		t.Fatalf("expected 2 updated jobs, got %d: %v", len(cron.updated), cron.updated)
	}
	if cron.jobs[0].Command != "php /home/bob/x.php" {
		t.Errorf("c1 command not rewritten: %q", cron.jobs[0].Command)
	}
	if cron.jobs[1].Command != "python3 /home/bob/task.py" {
		t.Errorf("c2 command not rewritten: %q", cron.jobs[1].Command)
	}
	if cron.jobs[2].Command != "echo hello" {
		t.Errorf("c3 command should not change: %q", cron.jobs[2].Command)
	}
	if !users.renameCalled || users.renamedTo != "bob" {
		t.Errorf("UpdateUsername should be called after cron pass: called=%v renamedTo=%q", users.renameCalled, users.renamedTo)
	}
}

func TestRenameUser_CronJobUpdateErrorStopsBeforePersist(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}, storedName: "alice"}
	doms := &renameDomains{}
	ag := &renameAgent{}
	d := Deps{Users: users, Domains: doms, Agent: ag}
	cron := &renameCron{
		jobs: []*models.CronJob{
			{ID: "c1", UserID: "u1", Command: "php /home/alice/x.php", Schedule: "* * * * *", Enabled: true},
		},
		updateErr: errors.New("update failed"),
	}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}, CronJobs: cron}

	err := RenameUser(context.Background(), d, rd, baseTarget(), "bob")
	if err == nil {
		t.Fatal("expected cron update error to propagate")
	}
	if !strings.Contains(err.Error(), "rewrite cron job commands") {
		t.Errorf("error %q does not mention cron job commands", err.Error())
	}
	if users.renameCalled {
		t.Error("UpdateUsername must NOT be called when cron update fails")
	}
}

func TestRenameUser_CronJobsNilSkips(t *testing.T) {
	users := &renameUsers{existing: map[string]*models.User{}, storedName: "alice"}
	doms := &renameDomains{}
	ag := &renameAgent{}
	d := Deps{Users: users, Domains: doms, Agent: ag}
	rd := RenameDeps{FtpAccounts: &renameFtp{}, PythonApps: &renamePython{}}
	// CronJobs nil → no panic, rename completes.

	if err := RenameUser(context.Background(), d, rd, baseTarget(), "bob"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if !users.renameCalled || users.renamedTo != "bob" {
		t.Errorf("UpdateUsername should still be called: called=%v renamedTo=%q", users.renameCalled, users.renamedTo)
	}
}
