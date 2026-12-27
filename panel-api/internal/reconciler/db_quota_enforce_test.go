package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type dbqUsersRepo struct {
	repository.UserRepository
	rows []models.User
}

func (f *dbqUsersRepo) List(context.Context, repository.ListOptions) ([]models.User, int64, error) {
	return f.rows, int64(len(f.rows)), nil
}

type dbqPkgRepo struct {
	repository.PackageRepository
	pkg *models.HostingPackage
	err error
}

func (f *dbqPkgRepo) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return f.pkg, f.err
}

func TestDBQuota_UncappedUserRestoresFrozenDatabases(t *testing.T) {
	pid := "p1"
	tests := []struct {
		name string
		user models.User
		pkg  *models.HostingPackage
		err  error
	}{
		{name: "no package", user: models.User{ID: "u1"}},
		{name: "zero quota", user: models.User{ID: "u1", PackageID: &pid}, pkg: &models.HostingPackage{DiskQuotaMB: 0}},
		{name: "missing package", user: models.User{ID: "u1", PackageID: &pid}, err: repository.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ag := &fakeAgent{}
			r := dbqReconciler(t, ag, 100<<20)
			ag.resultByMethod["db.writes.frozen"] = json.RawMessage(`{"schemas":["tenant_db"]}`)
			ag.resultByMethod["db.writes.set"] = json.RawMessage(`{"db_name":"tenant_db","frozen":false,"changed":true}`)
			r.packages = &dbqPkgRepo{pkg: tt.pkg, err: tt.err}
			r.users = &dbqUsersRepo{rows: []models.User{tt.user}}
			r.reconcileDBQuotaEnforce(context.Background())
			if n := dbFreezeCalls(ag, false); n != 1 {
				t.Fatalf("uncapped restore calls = %d, want 1", n)
			}
		})
	}
}

func TestDBQuota_PackageLookupErrorDoesNotRestoreOrFreeze(t *testing.T) {
	ag := &fakeAgent{resultByMethod: map[string]json.RawMessage{
		"db.usage.by_schema": json.RawMessage(`{"schemas":[{"schema":"tenant_db","bytes":157286400}]}`),
		"db.writes.frozen":   json.RawMessage(`{"schemas":["tenant_db"]}`),
	}}
	pid := "p1"
	r := dbqReconciler(t, ag, 150<<20)
	ag.resultByMethod["db.writes.frozen"] = json.RawMessage(`{"schemas":["tenant_db"]}`)
	r.packages = &dbqPkgRepo{err: errors.New("database unavailable")}
	r.users = &dbqUsersRepo{rows: []models.User{{ID: "u1", PackageID: &pid}}}
	r.reconcileDBQuotaEnforce(context.Background())
	if n := dbFreezeCalls(ag, false) + dbFreezeCalls(ag, true); n != 0 {
		t.Fatalf("package lookup failure caused writes.set calls = %d, want 0", n)
	}
}

type dbqDBRepo struct {
	repository.DatabaseRepository
	rows []models.Database
}

func (f *dbqDBRepo) ListByUserID(_ context.Context, userID string, _ repository.ListOptions) ([]models.Database, int64, error) {
	out := []models.Database{}
	for _, d := range f.rows {
		if d.UserID == userID {
			out = append(out, d)
		}
	}
	return out, int64(len(out)), nil
}

type dbqGrantRepo struct {
	repository.DatabaseUserGrantRepository
	rows []models.DatabaseUserGrant
}

func (f *dbqGrantRepo) ListByDatabaseID(_ context.Context, dbID string) ([]models.DatabaseUserGrant, error) {
	var out []models.DatabaseUserGrant
	for _, g := range f.rows {
		if g.DatabaseID == dbID {
			out = append(out, g)
		}
	}
	return out, nil
}

type dbqDBUserRepo struct {
	repository.DatabaseUserRepository
	rows map[string]models.DatabaseUser
}

func (f *dbqDBUserRepo) FindByID(_ context.Context, id string) (*models.DatabaseUser, error) {
	u, ok := f.rows[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return &u, nil
}

// dbqReconciler builds the sweep harness: one tenant (u1, package quota
// 100 MiB) with one mariadb database db1 owned by db-user alice (rw).
func dbqReconciler(t *testing.T, ag *fakeAgent, usedBytes int64) *Reconciler {
	t.Helper()
	pid := "p1"
	ag.resultByMethod = map[string]json.RawMessage{
		"db.usage.by_schema": json.RawMessage(
			`{"schemas":[{"schema":"tenant_db","bytes":` + jsonInt(usedBytes) + `}]}`),
		"db.writes.frozen": json.RawMessage(`{"schemas":[]}`),
		"db.writes.set":    json.RawMessage(`{"db_name":"tenant_db","frozen":true,"changed":true}`),
	}
	r := New(nil, &dbqUsersRepo{rows: []models.User{{ID: "u1", PackageID: &pid}}}, ag, slog.Default(), Config{})
	r.WithPackages(&dbqPkgRepo{pkg: &models.HostingPackage{ID: "p1", DiskQuotaMB: 100}})
	r.WithDBQuotaEnforce(&dbqDBRepo{rows: []models.Database{{ID: "d1", UserID: "u1", Name: "tenant_db", Engine: "mariadb"}}})
	r.WithDBQuotaGrants(
		&dbqGrantRepo{rows: []models.DatabaseUserGrant{
			{ID: "g1", DatabaseID: "d1", DatabaseUserID: "du1", GrantLevel: "rw", Privileges: "ALL"},
			{ID: "g2", DatabaseID: "d1", DatabaseUserID: "du2", GrantLevel: "custom", Privileges: "SELECT,INSERT"},
			{ID: "g3", DatabaseID: "other", DatabaseUserID: "du1", GrantLevel: "ro", Privileges: "SELECT"},
		}},
		&dbqDBUserRepo{rows: map[string]models.DatabaseUser{
			"du1": {ID: "du1", Username: "alice", Engine: "mariadb"},
			"du2": {ID: "du2", Username: "bob", Engine: "mariadb"},
		}})
	return r
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func dbqCalls(a *fakeAgent, method string) int {
	n := 0
	for _, c := range a.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

// JAB-243: at/over quota → write privileges revoked, SELECT-preserving set.
func TestDBQuota_OverQuotaFreezesWrites(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 150<<20) // 150 MiB used, 100 MiB quota
	r.reconcileDBQuotaEnforce(context.Background())
	freezes := 0
	for _, c := range ag.calls {
		if c.method != "db.writes.set" {
			continue
		}
		p := c.params.(map[string]any)
		if p["freeze"] == true {
			freezes++
		}
	}
	if freezes != 1 {
		t.Fatalf("freeze calls = %d, want 1", freezes)
	}
}

// JAB-243: under 90% → a restore (unfreeze) call fires. Because state
// lives in the agent snapshot (not panel memory), restore does not
// depend on this process having observed the freeze — the restart bug
// the live smoke caught.
func TestDBQuota_RestoreFiresIndependentOfPanelMemory(t *testing.T) {
	ag := &fakeAgent{}
	// Fresh reconciler (empty memory, as after a restart) sees an
	// under-quota tenant: it must still call restore. The agent reports
	// changed=true only when a snapshot was actually cleared.
	r := dbqReconciler(t, ag, 10)
	ag.resultByMethod["db.usage.by_schema"] = json.RawMessage(`{"schemas":[{"schema":"tenant_db","bytes":10}]}`)
	ag.resultByMethod["db.writes.set"] = json.RawMessage(`{"db_name":"tenant_db","frozen":false,"changed":true}`)
	r.reconcileDBQuotaEnforce(context.Background())
	if n := dbFreezeCalls(ag, false); n != 1 {
		t.Fatalf("restore call after restart = %d, want 1 (must not depend on panel memory)", n)
	}
}

// JAB-243: when the agent reports changed=false (already in the desired
// state), no notification and no spurious transition.
func TestDBQuota_NoChangeNoNotify(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 150<<20)
	ag.resultByMethod["db.writes.set"] = json.RawMessage(`{"db_name":"tenant_db","frozen":true,"changed":false}`)
	r.reconcileDBQuotaEnforce(context.Background())
	// A freeze call was made (over quota) but changed=false → no repeat.
	if n := dbFreezeCalls(ag, true); n != 1 {
		t.Fatalf("freeze call = %d, want 1", n)
	}
}

// dbFreezeCalls counts db.writes.set calls with the given freeze value.
func dbFreezeCalls(a *fakeAgent, freeze bool) int {
	n := 0
	for _, c := range a.calls {
		if c.method != "db.writes.set" {
			continue
		}
		if c.params.(map[string]any)["freeze"] == freeze {
			n++
		}
	}
	return n
}

// JAB-243 hysteresis: between 90% and 100% nothing changes in either
// direction.
func TestDBQuota_HysteresisHoldsState(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 95<<20) // 95% — never frozen, never restored
	r.reconcileDBQuotaEnforce(context.Background())
	if len(ag.calls) != 2 || dbqCalls(ag, "db.writes.set") != 0 {
		t.Fatalf("agent calls at 95%% = %v, want usage and snapshot queries only", ag.calls)
	}
	// Frozen tenant at 95%: stays frozen (no restore below-100 flap).
	ag2 := &fakeAgent{}
	r2 := dbqReconciler(t, ag2, 150<<20)
	r2.reconcileDBQuotaEnforce(context.Background())
	ag2.resultByMethod["db.usage.by_schema"] = json.RawMessage(
		`{"schemas":[{"schema":"tenant_db","bytes":` + jsonInt(95<<20) + `}]}`)
	r2.dbQuotaEnforceLastRun = r2.dbQuotaEnforceLastRun.Add(-2 * dbQuotaEnforceInterval)
	r2.reconcileDBQuotaEnforce(context.Background())
	if n := dbFreezeCalls(ag2, false); n != 0 {
		t.Fatalf("95%% restored a frozen tenant — hysteresis broken (restores=%d)", n)
	}
}

// JAB-243: postgres databases are excluded from both the sum and the
// grant convergence.
func TestDBQuota_PostgresExcluded(t *testing.T) {
	ag := &fakeAgent{}
	pid := "p1"
	ag.resultByMethod = map[string]json.RawMessage{
		"db.usage.by_schema": json.RawMessage(`{"schemas":[]}`),
		"db.writes.frozen":   json.RawMessage(`{"schemas":[]}`),
	}
	r := New(nil, &dbqUsersRepo{rows: []models.User{{ID: "u1", PackageID: &pid}}}, ag, slog.Default(), Config{})
	r.WithPackages(&dbqPkgRepo{pkg: &models.HostingPackage{ID: "p1", DiskQuotaMB: 100}})
	r.WithDBQuotaEnforce(&dbqDBRepo{rows: []models.Database{{ID: "d1", UserID: "u1", Name: "pg_db", Engine: "postgres"}}})
	r.reconcileDBQuotaEnforce(context.Background())
	if len(ag.calls) != 2 || dbqCalls(ag, "db.writes.set") != 0 {
		t.Fatalf("pg-only tenant caused grant traffic: %v", ag.calls)
	}
}

// dbqStampRewound reports whether the run stamp sits at the retry point
// (now + retry - interval), within one second.
func dbqStampRewound(r *Reconciler) bool {
	want := time.Now().Add(dbQuotaEnforceRetry - dbQuotaEnforceInterval)
	return !r.dbQuotaEnforceLastRun.After(want.Add(time.Second))
}

func dbqStampNow(r *Reconciler) bool {
	return time.Since(r.dbQuotaEnforceLastRun) < time.Second
}

// A failed usage query must not cost a full hour: the next pass runs after
// dbQuotaEnforceRetry.
func TestDBQuota_UsageFailureRetriesSoon(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 150<<20)
	ag.errByMethod = map[string]error{"db.usage.by_schema": errors.New("timeout")}
	r.reconcileDBQuotaEnforce(context.Background())
	if !dbqStampRewound(r) {
		t.Fatalf("stamp %v not rewound to the retry point", r.dbQuotaEnforceLastRun)
	}
	r.dbQuotaEnforceLastRun = r.dbQuotaEnforceLastRun.Add(-dbQuotaEnforceRetry - time.Second)
	ag.errByMethod = nil
	before := dbqCalls(ag, "db.usage.by_schema")
	r.reconcileDBQuotaEnforce(context.Background())
	if got := dbqCalls(ag, "db.usage.by_schema"); got != before+1 {
		t.Fatalf("usage calls = %d, want %d", got, before+1)
	}
	if n := dbFreezeCalls(ag, true); n != 1 {
		t.Fatalf("freeze calls = %d, want 1", n)
	}
}

func TestDBQuota_DecodeFailureRetriesSoon(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 150<<20)
	ag.resultByMethod["db.usage.by_schema"] = json.RawMessage(`not json`)
	r.reconcileDBQuotaEnforce(context.Background())
	if !dbqStampRewound(r) {
		t.Fatalf("stamp %v not rewound to the retry point", r.dbQuotaEnforceLastRun)
	}
}

func TestDBQuota_SuccessKeepsHourlyCadence(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 150<<20)
	r.reconcileDBQuotaEnforce(context.Background())
	if !dbqStampNow(r) {
		t.Fatalf("stamp %v not within 1s of now", r.dbQuotaEnforceLastRun)
	}
	n := len(ag.calls)
	r.reconcileDBQuotaEnforce(context.Background())
	if len(ag.calls) != n {
		t.Fatalf("second pass made %d agent calls, want 0", len(ag.calls)-n)
	}
}

func TestDBQuota_FrozenQueryFailureDoesNotRewind(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 150<<20)
	ag.errByMethod = map[string]error{"db.writes.frozen": errors.New("boom")}
	r.reconcileDBQuotaEnforce(context.Background())
	if dbqCalls(ag, "db.usage.by_schema") != 1 || dbFreezeCalls(ag, true) != 1 {
		t.Fatalf("pass did not run through: %v", ag.calls)
	}
	if !dbqStampNow(r) {
		t.Fatalf("stamp %v was rewound", r.dbQuotaEnforceLastRun)
	}
}

// A restore of a frozen database carries the panel's grant rows of that
// database (and no other); a freeze, or a restore of a database that is not
// frozen, carries none.
func TestDBQuota_RestoreSendsTheGrantRowsOfTheDatabase(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 10)
	ag.resultByMethod["db.writes.frozen"] = json.RawMessage(`{"schemas":["tenant_db"]}`)
	ag.resultByMethod["db.writes.set"] = json.RawMessage(`{"db_name":"tenant_db","frozen":false,"changed":true}`)
	r.reconcileDBQuotaEnforce(context.Background())
	var params map[string]any
	for _, c := range ag.calls {
		if c.method == "db.writes.set" {
			params = c.params.(map[string]any)
		}
	}
	got, ok := params["grants"].([]dbQuotaGrantIntent)
	if !ok || len(got) != 2 {
		t.Fatalf("grants = %#v, want the 2 rows of d1", params["grants"])
	}
	if got[0] != (dbQuotaGrantIntent{DBUserName: "alice", GrantLevel: "rw", Privileges: "ALL"}) ||
		got[1] != (dbQuotaGrantIntent{DBUserName: "bob", GrantLevel: "custom", Privileges: "SELECT,INSERT"}) {
		t.Fatalf("grants = %#v", got)
	}
}

func TestDBQuota_FreezeAndUnfrozenRestoreSendNoGrants(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 150<<20)
	r.reconcileDBQuotaEnforce(context.Background())
	ag2 := &fakeAgent{}
	r2 := dbqReconciler(t, ag2, 10) // frozen list is empty
	r2.reconcileDBQuotaEnforce(context.Background())
	for _, a := range []*fakeAgent{ag, ag2} {
		if dbqCalls(a, "db.writes.set") != 1 {
			t.Fatalf("calls = %v", a.calls)
		}
		for _, c := range a.calls {
			if _, has := c.params.(map[string]any)["grants"]; c.method == "db.writes.set" && has {
				t.Fatalf("sent grants on %v", c.params)
			}
		}
	}
}

// Without the grant repositories a frozen database is not restored: the agent
// would have nothing to grant, so the freeze stays until the next pass.
func TestDBQuota_RestoreWaitsWhenGrantRowsUnavailable(t *testing.T) {
	ag := &fakeAgent{}
	r := dbqReconciler(t, ag, 10)
	r.dbQuotaGrants = nil
	ag.resultByMethod["db.writes.frozen"] = json.RawMessage(`{"schemas":["tenant_db"]}`)
	r.reconcileDBQuotaEnforce(context.Background())
	if n := dbqCalls(ag, "db.writes.set"); n != 0 {
		t.Fatalf("restore sent without grant rows: %d calls", n)
	}
}
