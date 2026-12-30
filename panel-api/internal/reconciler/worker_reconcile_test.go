package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// workerRepo serves fixed rows. byID answers FindByID (a row that exists but
// that ListAll did not return is "created since the pass read the rows").
type workerRepo struct {
	repository.BackgroundWorkerRepository
	rows    []*models.BackgroundWorker
	byID    map[string]*models.BackgroundWorker
	listErr error
	reads   int
}

func (f *workerRepo) ListAll(context.Context) ([]*models.BackgroundWorker, error) {
	f.reads++
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]*models.BackgroundWorker, 0, len(f.rows))
	for _, w := range f.rows {
		c := *w
		out = append(out, &c)
	}
	return out, nil
}

func (f *workerRepo) FindByID(_ context.Context, id string) (*models.BackgroundWorker, error) {
	if w, ok := f.byID[id]; ok {
		c := *w
		return &c, nil
	}
	return nil, repository.ErrNotFound
}

func (f *workerRepo) SetLastError(context.Context, string, *string) error { return nil }

// workerHostAgent plays the host: worker.apply puts a unit on it, worker.remove
// takes it off, worker.list shows the units. Every call is recorded.
type workerHostAgent struct {
	units   map[string]string // job id -> User=
	calls   []workerCall
	listErr error
	failOn  map[string]error
}

type workerCall struct {
	method string
	params any
}

func (a *workerHostAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, workerCall{method, params})
	if err := a.failOn[method]; err != nil {
		return nil, err
	}
	switch method {
	case "worker.list":
		if a.listErr != nil {
			return nil, a.listErr
		}
		resp := struct {
			Units []agentwire.WorkerUnit `json:"units"`
		}{Units: []agentwire.WorkerUnit{}}
		for id, owner := range a.units {
			resp.Units = append(resp.Units, agentwire.WorkerUnit{JobID: id, Username: owner})
		}
		return json.Marshal(resp)
	case "worker.apply":
		p := params.(agentwire.WorkerApplyParams)
		a.units[p.JobID] = p.Username
	case "worker.remove":
		delete(a.units, params.(agentwire.WorkerJobParams).JobID)
	}
	return json.RawMessage(`{}`), nil
}

func (a *workerHostAgent) of(method string) []workerCall {
	var out []workerCall
	for _, c := range a.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func (a *workerHostAgent) applies() []agentwire.WorkerApplyParams {
	var out []agentwire.WorkerApplyParams
	for _, c := range a.of("worker.apply") {
		out = append(out, c.params.(agentwire.WorkerApplyParams))
	}
	return out
}

func (a *workerHostAgent) removes() []agentwire.WorkerJobParams {
	var out []agentwire.WorkerJobParams
	for _, c := range a.of("worker.remove") {
		out = append(out, c.params.(agentwire.WorkerJobParams))
	}
	return out
}

// workerConts answers the pass's one ListAll and the per-account Get the
// apply re-reads right before it sends, from the same rows.
type workerConts struct {
	repository.AccountContainmentRepository
	rows []models.AccountContainment
	err  error
}

func (c *workerConts) ListAll(context.Context) ([]models.AccountContainment, error) {
	return c.rows, c.err
}

func (c *workerConts) Get(_ context.Context, userID string) (*models.AccountContainment, error) {
	if c.err != nil {
		return nil, c.err
	}
	for i := range c.rows {
		if c.rows[i].UserID == userID {
			return &c.rows[i], nil
		}
	}
	return nil, repository.ErrNotFound
}

type workerFixture struct {
	r     *Reconciler
	repo  *workerRepo
	ag    *workerHostAgent
	pkgs  *cronShellPkgs
	conts *workerConts
	alice *models.User
	row   *models.BackgroundWorker
}

// newWorkerFixture has alice (a package with SSH) and one enabled worker of
// hers, not yet on the host.
func newWorkerFixture(t *testing.T) *workerFixture {
	t.Helper()
	const pkg = "p-ssh"
	f := &workerFixture{
		alice: cronSweepUser("u-alice", "alice", false),
		ag:    &workerHostAgent{units: map[string]string{}},
		pkgs: &cronShellPkgs{byID: map[string]*models.HostingPackage{
			pkg:      {ID: pkg, SSHEnabled: true},
			"p-none": {ID: "p-none"},
		}},
		conts: &workerConts{},
	}
	pk := pkg
	f.alice.PackageID = &pk
	f.row = &models.BackgroundWorker{
		ID: ids.NewULID(), UserID: "u-alice", Name: "queue", Argv: []string{"php", "artisan", "queue:work"},
		Workdir: "/home/alice", Restart: "on-failure", RestartSec: 5, Enabled: true,
	}
	f.repo = &workerRepo{rows: []*models.BackgroundWorker{f.row}, byID: map[string]*models.BackgroundWorker{f.row.ID: f.row}}
	f.build()
	return f
}

func (f *workerFixture) build() {
	f.r = newCronSweepReconciler(nil, &fakeCronRepo{}, f.alice).
		WithPackages(f.pkgs).
		WithAccountContainments(f.conts).
		WithBackgroundWorkers(f.repo, nil)
	f.r.agent = f.ag
}

func (f *workerFixture) tick() { f.r.reconcileBackgroundWorkers(context.Background()) }

func TestReconcileWorkers_ReadErrorsMeanNoAgentCall(t *testing.T) {
	f := newWorkerFixture(t)
	f.repo.listErr = errors.New("db down")
	f.tick()
	if len(f.ag.calls) != 0 {
		t.Errorf("worker rows unreadable: agent called: %v", f.ag.calls)
	}

	f = newWorkerFixture(t)
	f.conts.err = errors.New("db down")
	f.build()
	f.tick()
	if len(f.ag.calls) != 0 {
		t.Errorf("containments unreadable: agent called: %v", f.ag.calls)
	}

	// Containments not wired at all: fail closed, nothing is started.
	f = newWorkerFixture(t)
	f.r.accountContainments = nil
	f.tick()
	if len(f.ag.calls) != 0 {
		t.Errorf("no containment repository: agent called: %v", f.ag.calls)
	}
}

func TestReconcileWorkers_EffectiveEnabled(t *testing.T) {
	for name, tc := range map[string]struct {
		mut  func(*workerFixture)
		want bool
	}{
		"healthy":              {func(*workerFixture) {}, true},
		"suspended":            {func(f *workerFixture) { f.alice.Suspended = true }, false},
		"cron contained":       {func(f *workerFixture) { f.conts.rows = []models.AccountContainment{{UserID: "u-alice", Cron: true}} }, false},
		"contained, not cron":  {func(f *workerFixture) { f.conts.rows = []models.AccountContainment{{UserID: "u-alice", Egress: true}} }, true},
		"package without SSH":  {func(f *workerFixture) { n := "p-none"; f.alice.PackageID = &n }, false},
		"no package":           {func(f *workerFixture) { f.alice.PackageID = nil }, false},
		"row disabled by user": {func(f *workerFixture) { f.row.Enabled = false }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerFixture(t)
			tc.mut(f)
			f.build()
			f.tick()
			got := f.ag.applies()
			if len(got) != 1 {
				t.Fatalf("applies = %d, want 1", len(got))
			}
			if got[0].Enabled != tc.want || got[0].Username != "alice" {
				t.Errorf("apply = enabled %v for %q, want enabled %v for alice", got[0].Enabled, got[0].Username, tc.want)
			}
		})
	}
}

// The crash-loop case: a tick with nothing changed sends no worker.apply, so
// a worker that keeps crashing is not restarted every minute.
func TestReconcileWorkers_UnchangedTickSendsNothing(t *testing.T) {
	f := newWorkerFixture(t)
	f.tick()
	if n := len(f.ag.applies()); n != 1 {
		t.Fatalf("first tick: %d applies, want 1", n)
	}
	f.tick()
	f.tick()
	if n := len(f.ag.applies()); n != 1 {
		t.Errorf("unchanged ticks sent %d applies in all, want 1", n)
	}

	// A changed row: exactly one more, then quiet again.
	f.repo.rows[0].RestartSec = 9
	f.repo.byID[f.row.ID] = f.repo.rows[0]
	f.tick()
	f.tick()
	got := f.ag.applies()
	if len(got) != 2 || got[1].RestartSec != 9 {
		t.Errorf("after the edit: applies = %d, want 2 with restart_sec 9", len(got))
	}

	// The unit vanishing from the host sends it again.
	delete(f.ag.units, f.row.ID)
	f.tick()
	if n := len(f.ag.applies()); n != 3 {
		t.Errorf("unit gone from the host: %d applies, want 3", n)
	}
}

// A host list that fails is not an empty list: nothing is removed, and
// nothing is re-sent for a row whose params did not change.
func TestReconcileWorkers_ListErrorRemovesAndResendsNothing(t *testing.T) {
	f := newWorkerFixture(t)
	f.tick()
	orphan := ids.NewULID()
	f.ag.units[orphan] = "alice"
	f.ag.listErr = errors.New("agent down")
	f.ag.calls = nil
	f.tick()
	if len(f.ag.removes()) != 0 || len(f.ag.applies()) != 0 {
		t.Errorf("list failed: removes %v, applies %v", f.ag.removes(), f.ag.applies())
	}
}

func TestReconcileWorkers_UnitWithNoRowIsRemovedByItsOwner(t *testing.T) {
	f := newWorkerFixture(t)
	orphan, young := ids.NewULID(), ids.NewULID()
	f.ag.units[orphan] = "bob" // an account with no rows at all
	f.ag.units[young] = "alice"
	// young has a row that ListAll did not return: created since.
	f.repo.byID[young] = &models.BackgroundWorker{ID: young, UserID: "u-alice"}
	f.tick()
	got := f.ag.removes()
	if len(got) != 1 || got[0].JobID != orphan || got[0].Username != "bob" {
		t.Errorf("removes = %+v, want only the orphan, as bob", got)
	}
	if _, ok := f.ag.units[young]; !ok {
		t.Error("a worker created mid-pass lost its unit")
	}
}

func TestReconcileWorkers_NoRowsStillSweepsOrphans(t *testing.T) {
	f := newWorkerFixture(t)
	f.repo.rows, f.repo.byID = nil, nil
	orphan := ids.NewULID()
	f.ag.units[orphan] = "alice"
	f.tick()
	if got := f.ag.removes(); len(got) != 1 || got[0].JobID != orphan {
		t.Errorf("removes = %+v, want the orphan", got)
	}
}

// A unit whose User= is not its row's owner (a rename that left it behind) is
// removed as its unit owner, then the row is applied under the new name.
func TestReconcileWorkers_OwnerMismatchRemovesThenApplies(t *testing.T) {
	f := newWorkerFixture(t)
	f.ag.units[f.row.ID] = "oldname"
	f.tick()
	var order []string
	for _, c := range f.ag.calls {
		switch c.method {
		case "worker.remove":
			if p := c.params.(agentwire.WorkerJobParams); p.JobID != f.row.ID || p.Username != "oldname" {
				t.Errorf("remove = %+v, want the row's job as oldname", p)
			}
			order = append(order, "remove")
		case "worker.apply":
			if p := c.params.(agentwire.WorkerApplyParams); p.Username != "alice" || !p.Enabled {
				t.Errorf("apply = %+v, want alice, enabled", p)
			}
			order = append(order, "apply")
		}
	}
	if len(order) != 2 || order[0] != "remove" || order[1] != "apply" {
		t.Errorf("order = %v, want [remove apply]", order)
	}
}

// A package that loses SSH changes the effective enabled flag, so the next
// pass sends one apply that stops the unit.
func TestReconcileWorkers_SSHRevokedStopsTheWorker(t *testing.T) {
	f := newWorkerFixture(t)
	f.tick()
	n := "p-none"
	f.alice.PackageID = &n
	f.tick()
	f.tick()
	got := f.ag.applies()
	if len(got) != 2 || !got[0].Enabled || got[1].Enabled {
		t.Errorf("applies = %+v, want enabled then one disabled", got)
	}
}

// An owner that cannot be read gets nothing started or removed.
func TestReconcileWorkers_UnreadableOwnerIsSkipped(t *testing.T) {
	f := newWorkerFixture(t)
	f.row.UserID = "u-missing"
	f.repo.byID[f.row.ID] = f.row
	f.tick()
	if got := f.ag.applies(); len(got) != 0 {
		t.Errorf("applies = %+v for an owner that is not there", got)
	}
}

func (a *workerHostAgent) order() []string {
	var out []string
	for _, c := range a.calls {
		if c.method == "worker.hold_all" || c.method == "worker.apply" {
			out = append(out, c.method)
		}
	}
	return out
}

// Suspending an account stops all its background workers at once: a held
// account gets one worker.hold_all before its rows' applies, an account that
// is not held gets none.
func TestReconcileWorkers_HeldAccountGetsOneHoldAllBeforeItsRows(t *testing.T) {
	f := newWorkerFixture(t)
	second := *f.row
	second.ID = ids.NewULID()
	second.Name = "mail"
	f.repo.rows = append(f.repo.rows, &second)
	f.repo.byID[second.ID] = &second
	f.alice.Suspended = true
	f.build()
	f.tick()
	got := f.ag.order()
	want := []string{"worker.hold_all", "worker.apply", "worker.apply"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if h := f.ag.of("worker.hold_all")[0].params.(agentwire.WorkerUserParams); h.Username != "alice" {
		t.Errorf("hold_all for %q, want alice", h.Username)
	}

	f = newWorkerFixture(t)
	f.tick()
	if n := len(f.ag.of("worker.hold_all")); n != 0 {
		t.Errorf("account not held: %d hold_all calls, want 0", n)
	}
}

// releasedConts lists a cron containment but, by the time the account is
// read again under its lock, none is there: the account was released.
type releasedConts struct{ workerConts }

func (c *releasedConts) Get(context.Context, string) (*models.AccountContainment, error) {
	return nil, repository.ErrNotFound
}

func TestReconcileWorkers_ReleasedBeforeHoldAllSendsNoHoldAll(t *testing.T) {
	f := newWorkerFixture(t)
	f.conts.rows = []models.AccountContainment{{UserID: "u-alice", Cron: true}}
	f.r = newCronSweepReconciler(nil, &fakeCronRepo{}, f.alice).
		WithPackages(f.pkgs).
		WithAccountContainments(&releasedConts{*f.conts}).
		WithBackgroundWorkers(f.repo, nil)
	f.r.agent = f.ag
	f.tick()
	if n := len(f.ag.of("worker.hold_all")); n != 0 {
		t.Errorf("released account: %d hold_all calls, want 0", n)
	}
}
