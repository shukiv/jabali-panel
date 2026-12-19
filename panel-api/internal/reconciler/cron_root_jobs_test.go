package reconciler

// JAB-293 root jobs are system units that run as root, owned by an admin. The
// cron pass skipped every admin owner (no Linux account), so a root job was
// never re-applied — a unit kept whatever it was first written with — and its
// Last run was never harvested. Root jobs of an admin are now converged
// through their system units; a root row owned by a tenant must never be
// applied as root.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type cronCall struct {
	method    string
	username  string
	jobID     string
	runAsRoot bool
}

type cronRecordingAgent struct {
	mu    sync.Mutex
	calls []cronCall
}

func (a *cronRecordingAgent) Call(_ context.Context, method string, params interface{}) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := params.(map[string]any)
	c := cronCall{method: method}
	c.username, _ = p["username"].(string)
	c.jobID, _ = p["job_id"].(string)
	c.runAsRoot, _ = p["run_as_root"].(bool)
	a.calls = append(a.calls, c)
	if method == "cron.list" {
		return json.RawMessage(`{"unit_files":[]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (a *cronRecordingAgent) find(method, jobID string) (cronCall, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if c.method == method && c.jobID == jobID {
			return c, true
		}
	}
	return cronCall{}, false
}

func TestReconcileCron_AdminRootJobsGoThroughTheirSystemUnits(t *testing.T) {
	rootJob := &models.CronJob{ID: "01JR00TJ0B0000000000000001", UserID: "u-admin", Enabled: true, RunAsRoot: true, Command: "python3 /root/report.py"}
	rootOff := &models.CronJob{ID: "01JR00TJ0B0000000000000002", UserID: "u-admin", Enabled: false, RunAsRoot: true}
	adminPlain := &models.CronJob{ID: "01JR00TJ0B0000000000000003", UserID: "u-admin", Enabled: true}
	tenantRoot := &models.CronJob{ID: "01JR00TJ0B0000000000000004", UserID: "u-alice", Enabled: true, RunAsRoot: true}
	tenantOff := &models.CronJob{ID: "01JR00TJ0B0000000000000005", UserID: "u-alice", Enabled: false}
	jobs := []*models.CronJob{rootJob, rootOff, adminPlain, tenantRoot, tenantOff}
	byID := map[string]*models.CronJob{}
	for _, j := range jobs {
		byID[j.ID] = j
	}
	ag := &cronRecordingAgent{}
	r := newCronSweepReconciler(nil, &fakeCronRepo{listed: jobs, byID: byID},
		cronSweepUser("u-admin", "", true), cronSweepUser("u-alice", "alice", false))
	r.agent = ag

	r.reconcileCronJobs(context.Background())

	for _, want := range []cronCall{
		{"cron.apply", "root", rootJob.ID, true},
		{"cron.status", "root", rootJob.ID, true},
		{"cron.remove", "root", rootOff.ID, true},
	} {
		got, ok := ag.find(want.method, want.jobID)
		if !ok || got != want {
			t.Errorf("%s %s: got %+v (found=%v), want %+v", want.method, want.jobID, got, ok, want)
		}
	}
	for _, disabled := range []*models.CronJob{rootOff, tenantOff} {
		if c, ok := ag.find("cron.apply", disabled.ID); ok {
			t.Errorf("disabled job %s was applied: %+v", disabled.ID, c)
		}
		if _, ok := ag.find("cron.remove", disabled.ID); !ok {
			t.Errorf("disabled job %s did not receive cron.remove", disabled.ID)
		}
	}
	if c, ok := ag.find("cron.apply", adminPlain.ID); ok {
		t.Errorf("an admin's non-root job has no account to run in and must stay skipped; got %+v", c)
	}
	// A root row owned by a tenant breaks cronops' invariant; it must never
	// be applied as root.
	if c, ok := ag.find("cron.apply", tenantRoot.ID); ok && (c.runAsRoot || c.username != "alice") {
		t.Fatalf("a tenant-owned root row was applied as %+v; it must never run as root", c)
	}
}

type cronNoChangeAgent struct {
	applyCalls, removeCalls int
	alwaysNoChange          bool
}

func (a *cronNoChangeAgent) Call(_ context.Context, method string, _ interface{}) (json.RawMessage, error) {
	switch method {
	case "cron.list":
		return json.RawMessage(`{"unit_files":[]}`), nil
	case "cron.apply":
		a.applyCalls++
	case "cron.remove":
		a.removeCalls++
	}
	if a.alwaysNoChange || (method == "cron.apply" && a.applyCalls > 1) {
		return json.RawMessage(`{"no_change":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func TestReconcileCronCountsAgentChangesOnly(t *testing.T) {
	job := &models.CronJob{ID: "01JR00TJ0B0000000000000006", UserID: "u-alice", Enabled: true, Command: "php /home/alice/job.php"}
	ag := &cronNoChangeAgent{}
	cron := &fakeCronRepo{listed: []*models.CronJob{job}, byID: map[string]*models.CronJob{job.ID: job}}
	r := newCronSweepReconciler(nil, cron, cronSweepUser("u-alice", "alice", false))
	r.agent = ag
	var logs bytes.Buffer
	r.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.reconcileCronJobs(context.Background())
	logs.Reset()
	r.reconcileCronJobs(context.Background())
	if strings.Contains(logs.String(), "level=INFO msg=\"reconcile: cron jobs pass complete\"") {
		t.Fatalf("no-change second pass logged INFO: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "reconcile: cron jobs pass complete (no-op)") || !strings.Contains(logs.String(), "applied=0") {
		t.Fatalf("second pass did not report no-op counters: %s", logs.String())
	}
}

func TestReconcileCronNoChangeRemovalsAreNotCounted(t *testing.T) {
	job := &models.CronJob{ID: "01JR00TJ0B0000000000000007", UserID: "u-alice", Enabled: false}
	ag := &cronNoChangeAgent{alwaysNoChange: true}
	cron := &fakeCronRepo{listed: []*models.CronJob{job}, byID: map[string]*models.CronJob{job.ID: job}}
	r := newCronSweepReconciler(nil, cron, cronSweepUser("u-alice", "alice", false))
	r.agent = ag
	var logs bytes.Buffer
	r.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.reconcileCronJobs(context.Background())
	if ag.removeCalls == 0 {
		t.Fatal("disabled job did not call cron.remove")
	}
	if strings.Contains(logs.String(), "level=INFO msg=\"reconcile: cron jobs pass complete\"") || !strings.Contains(logs.String(), "removed=0") {
		t.Fatalf("no-change remove counted as changed: %s", logs.String())
	}
}

func TestReconcileRootCronCountsNoChangeApply(t *testing.T) {
	job := &models.CronJob{ID: "01JR00TJ0B0000000000000008", UserID: "u-admin", Enabled: true, RunAsRoot: true}
	ag := &cronNoChangeAgent{}
	cron := &fakeCronRepo{listed: []*models.CronJob{job}, byID: map[string]*models.CronJob{job.ID: job}}
	r := newCronSweepReconciler(nil, cron, cronSweepUser("u-admin", "", true))
	r.agent = ag
	var logs bytes.Buffer
	r.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.reconcileCronJobs(context.Background())
	logs.Reset()
	r.reconcileCronJobs(context.Background())
	if !strings.Contains(logs.String(), "reconcile: cron jobs pass complete (no-op)") || !strings.Contains(logs.String(), "applied=0") {
		t.Fatalf("root no-change apply was counted: %s", logs.String())
	}
}
