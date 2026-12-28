package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type fakeConnLimitRepo struct {
	repository.DBConnLimitRepository
	snap *repository.DBConnLimitSnapshot
	err  error
}

func (f *fakeConnLimitRepo) Snapshot(context.Context) (*repository.DBConnLimitSnapshot, error) {
	return f.snap, f.err
}

type fakeConnLimitSettings struct {
	repository.ServerSettingsRepository
	srv *models.ServerSettings
	err error
}

func (f *fakeConnLimitSettings) Get(context.Context) (*models.ServerSettings, error) {
	return f.srv, f.err
}

func connLimitSnap() *repository.DBConnLimitSnapshot {
	return &repository.DBConnLimitSnapshot{
		Accounts: []repository.DBConnLimitAccount{
			{Username: "alice", HasPackage: true, PackageCap: 20, PoolSum: 20}, // 50
			{Username: "bob", HasPackage: false, PoolSum: 120},                 // 130
			{Username: "carol", HasPackage: true, PackageCap: 80, PoolSum: 10}, // 90
			{Username: "_svc"}, // a legal panel username that gets no shadow account
		},
		MariaDBUsers: []repository.DBConnLimitUser{
			{Name: "alice_wp", Owner: "alice"},
			{Name: "bob_shop", Owner: "bob"},
			{Name: "carol_app", Owner: "carol"},
			{Name: "adminuser", Owner: ""},
			{Name: "root", Owner: "alice"},               // a service name is never sent
			{Name: "jabali_pdns", Owner: "alice"},        // nor is this
			{Name: "stalwartfan_wp", Owner: "alice"},     // a tenant name that only looks like one is sent
			{Name: "alice_mysqladmin", Owner: "alice"},   // a row the shadow rule already covers: once
			{Name: "jb_s_alice_wp", Owner: "alice"},      // never a row's limit; the load account rule owns it
			{Name: "jabali-stalwart-ro", Owner: "alice"}, // service
		},
		PostgresUsers:  []string{"alice_pg", "postgres", "jabali_x"},
		MariaDBDBNames: []string{"alice_wp", "bob_shop"},
	}
}

func connLimitFixture(t *testing.T, repo repository.DBConnLimitRepository, settings repository.ServerSettingsRepository) (*Reconciler, *fakeAgent) {
	t.Helper()
	ag := &fakeAgent{}
	r := New(&fakeDomainRepo{}, &fakeUserRepo{}, ag, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{Interval: time.Second}).
		WithDBConnLimits(repo)
	r.serverSettings = settings
	return r, ag
}

func connLimitCalls(ag *fakeAgent) []dbConnLimitPayload {
	ag.mu.Lock()
	defer ag.mu.Unlock()
	var out []dbConnLimitPayload
	for _, c := range ag.calls {
		if c.method == "db.connection_limits.apply" {
			raw, _ := json.Marshal(c.params)
			var p dbConnLimitPayload
			_ = json.Unmarshal(raw, &p)
			out = append(out, p)
		}
	}
	return out
}

func mariaLimits(p dbConnLimitPayload) map[string]int {
	m := map[string]int{}
	for _, e := range p.MariaDB {
		m[e.User] = e.Limit
	}
	return m
}

func TestBuildDBConnLimitPayload_PerAccountLimits(t *testing.T) {
	m := mariaLimits(buildDBConnLimitPayload(connLimitSnap(), 25))
	for name, want := range map[string]int{
		"alice_wp": 50, "alice_mysqladmin": 50, // package cap 20 + pools 10+10
		"bob_shop": 130, "bob_mysqladmin": 130, // no package, pools 80+40
		"carol_app": 90, "carol_mysqladmin": 90, // another account is not raised by them
		"adminuser":      50, // an owner with no username gets the floor
		"stalwartfan_wp": 50, // a tenant name, not a service one
	} {
		if m[name] != want {
			t.Errorf("%s = %d, want %d", name, m[name], want)
		}
	}
}

func TestBuildDBConnLimitPayload_NeverAServiceName(t *testing.T) {
	p := buildDBConnLimitPayload(connLimitSnap(), 25)
	for _, e := range p.MariaDB {
		switch e.User {
		case "root", "jabali_pdns", "jabali-stalwart-ro", "mysql", "mariadb.sys", "crowdsec", "jabali", "debian-sys-maint":
			t.Errorf("service name %q sent", e.User)
		}
		if strings.HasPrefix(e.User, "jb_s_") && e.Limit != 4 {
			t.Errorf("%s limit %d, want 4", e.User, e.Limit)
		}
	}
	for _, e := range p.Postgres {
		if e.Role == "postgres" || e.Role == "jabali_x" {
			t.Errorf("service role %q sent", e.Role)
		}
	}
}

// Test 4: every jb_s_ entry has the limit 4, one per MariaDB database.
func TestBuildDBConnLimitPayload_LoadAccountsGetFour(t *testing.T) {
	m := mariaLimits(buildDBConnLimitPayload(connLimitSnap(), 25))
	n := 0
	for name, l := range m {
		if strings.HasPrefix(name, "jb_s_") {
			n++
			if l != 4 {
				t.Errorf("%s limit %d, want 4", name, l)
			}
		}
	}
	if n != 2 || m["jb_s_alice_wp"] != 4 || m["jb_s_bob_shop"] != 4 {
		t.Fatalf("load accounts = %v", m)
	}
}

// A database whose name starts with an underscore has the load account
// jb_s__x_shop, and it is sent with the load-account limit.
func TestBuildDBConnLimitPayload_LoadAccountOfUnderscoreName(t *testing.T) {
	snap := connLimitSnap()
	snap.MariaDBDBNames = append(snap.MariaDBDBNames, "_x_shop")
	m := mariaLimits(buildDBConnLimitPayload(snap, 25))
	if got, ok := m["jb_s__x_shop"]; !ok || got != 4 {
		t.Fatalf("jb_s__x_shop = %d (present %v), want 4", got, ok)
	}
}

func TestBuildDBConnLimitPayload_PostgresAndShadows(t *testing.T) {
	p := buildDBConnLimitPayload(connLimitSnap(), 25)
	got := map[string]int{}
	for _, e := range p.Postgres {
		got[e.Role] = e.Limit
	}
	for _, name := range []string{"alice_pg", "alice_pgadmin", "bob_pgadmin", "carol_pgadmin"} {
		if got[name] != 25 {
			t.Errorf("%s = %d, want 25", name, got[name])
		}
	}
	if _, ok := got["_svc_pgadmin"]; ok {
		t.Error("an account that gets no shadow was sent one")
	}
	if len(buildDBConnLimitPayload(connLimitSnap(), 0).Postgres) != 0 {
		t.Error("pgLimit 0 must send no PostgreSQL entry: CONNECTION LIMIT 0 locks roles out")
	}
}

func TestBuildDBConnLimitPayload_SortedAndStable(t *testing.T) {
	a, _ := json.Marshal(buildDBConnLimitPayload(connLimitSnap(), 25))
	snap := connLimitSnap()
	snap.MariaDBUsers[0], snap.MariaDBUsers[2] = snap.MariaDBUsers[2], snap.MariaDBUsers[0]
	b, _ := json.Marshal(buildDBConnLimitPayload(snap, 25))
	if string(a) != string(b) {
		t.Fatalf("payload depends on row order:\n%s\n%s", a, b)
	}
}

func TestReconcileDBConnLimits_SendsOneCall(t *testing.T) {
	r, ag := connLimitFixture(t, &fakeConnLimitRepo{snap: connLimitSnap()}, &fakeConnLimitSettings{srv: &models.ServerSettings{PostgresEnabled: true, PostgresMaxConnectionsPerUser: 25}})
	r.reconcileDBConnLimits(context.Background())
	calls := connLimitCalls(ag)
	if len(calls) != 1 || len(calls[0].MariaDB) == 0 || len(calls[0].Postgres) == 0 {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestReconcileDBConnLimits_PostgresOffSendsNoRoles(t *testing.T) {
	r, ag := connLimitFixture(t, &fakeConnLimitRepo{snap: connLimitSnap()}, &fakeConnLimitSettings{srv: &models.ServerSettings{PostgresEnabled: false, PostgresMaxConnectionsPerUser: 25}})
	r.reconcileDBConnLimits(context.Background())
	calls := connLimitCalls(ag)
	if len(calls) != 1 || len(calls[0].Postgres) != 0 {
		t.Fatalf("calls = %+v", calls)
	}
}

// A failed read sends nothing: limits worked out from part of the data would
// put accounts on the wrong number.
func TestReconcileDBConnLimits_FailedReadSendsNothing(t *testing.T) {
	good := &fakeConnLimitSettings{srv: &models.ServerSettings{}}
	for name, c := range map[string]struct {
		repo     repository.DBConnLimitRepository
		settings repository.ServerSettingsRepository
	}{
		"rows (packages, pools, users)": {&fakeConnLimitRepo{err: errors.New("db down")}, good},
		"settings":                      {&fakeConnLimitRepo{snap: connLimitSnap()}, &fakeConnLimitSettings{err: errors.New("db down")}},
	} {
		r, ag := connLimitFixture(t, c.repo, c.settings)
		r.reconcileDBConnLimits(context.Background())
		if calls := connLimitCalls(ag); len(calls) != 0 {
			t.Fatalf("%s read failed but the agent was called: %+v", name, calls)
		}
	}
}

func TestReconcileDBConnLimits_SteadyTickSendsNothingAndAChangeIsSentAtOnce(t *testing.T) {
	repo := &fakeConnLimitRepo{snap: connLimitSnap()}
	r, ag := connLimitFixture(t, repo, &fakeConnLimitSettings{srv: &models.ServerSettings{}})
	r.reconcileDBConnLimits(context.Background())
	r.reconcileDBConnLimits(context.Background())
	if n := len(connLimitCalls(ag)); n != 1 {
		t.Fatalf("calls after a steady tick = %d, want 1", n)
	}
	repo.snap.Accounts[0].PackageCap = 200 // a package change
	r.reconcileDBConnLimits(context.Background())
	calls := connLimitCalls(ag)
	if len(calls) != 2 || mariaLimits(calls[1])["alice_wp"] != 210 {
		t.Fatalf("calls after a package change = %+v", calls)
	}
}
