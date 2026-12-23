package workerops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type agentCall struct {
	Method string
	Params any
}

// fakeAgent records every call; fail maps a method to the error it returns.
type fakeAgent struct {
	calls []agentCall
	fail  map[string]error
}

func (a *fakeAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, agentCall{method, params})
	if err := a.fail[method]; err != nil {
		return nil, err
	}
	return json.RawMessage(`{}`), nil
}

func (a *fakeAgent) lastApply(t *testing.T) agentwire.WorkerApplyParams {
	t.Helper()
	for i := len(a.calls) - 1; i >= 0; i-- {
		if a.calls[i].Method == "worker.apply" {
			return a.calls[i].Params.(agentwire.WorkerApplyParams)
		}
	}
	t.Fatal("no worker.apply call")
	return agentwire.WorkerApplyParams{}
}

// fakeContain answers Get from row (nil = no containment) or err.
type fakeContain struct {
	repository.AccountContainmentRepository
	row *models.AccountContainment
	err error
}

func (f fakeContain) Get(context.Context, string) (*models.AccountContainment, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.row == nil {
		return nil, repository.ErrNotFound
	}
	return f.row, nil
}

// memRepo is an in-memory BackgroundWorkerRepository.
type memRepo struct {
	rows map[string]*models.BackgroundWorker
}

func newMemRepo() *memRepo { return &memRepo{rows: map[string]*models.BackgroundWorker{}} }

func (m *memRepo) dup(w *models.BackgroundWorker) bool {
	for _, r := range m.rows {
		if r.ID != w.ID && r.UserID == w.UserID && r.Name == w.Name {
			return true
		}
	}
	return false
}
func (m *memRepo) Create(_ context.Context, w *models.BackgroundWorker) error {
	if m.dup(w) {
		return repository.ErrConflict
	}
	c := *w
	m.rows[w.ID] = &c
	return nil
}
func (m *memRepo) FindByID(_ context.Context, id string) (*models.BackgroundWorker, error) {
	r, ok := m.rows[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	c := *r
	return &c, nil
}
func (m *memRepo) ListByUserID(_ context.Context, u string) ([]*models.BackgroundWorker, error) {
	var out []*models.BackgroundWorker
	for _, r := range m.rows {
		if r.UserID == u {
			c := *r
			out = append(out, &c)
		}
	}
	return out, nil
}
func (m *memRepo) ListAll(context.Context) ([]*models.BackgroundWorker, error) {
	var out []*models.BackgroundWorker
	for _, r := range m.rows {
		c := *r
		out = append(out, &c)
	}
	return out, nil
}
func (m *memRepo) CountByUserID(ctx context.Context, u string) (int64, error) {
	l, _ := m.ListByUserID(ctx, u)
	return int64(len(l)), nil
}
func (m *memRepo) Update(_ context.Context, w *models.BackgroundWorker) error {
	if _, ok := m.rows[w.ID]; !ok {
		return repository.ErrNotFound
	}
	if m.dup(w) {
		return repository.ErrConflict
	}
	c := *w
	m.rows[w.ID] = &c
	return nil
}
func (m *memRepo) SetLastError(_ context.Context, id string, msg *string) error {
	r, ok := m.rows[id]
	if !ok {
		return repository.ErrNotFound
	}
	r.LastError = msg
	return nil
}
func (m *memRepo) Delete(_ context.Context, id string) error { delete(m.rows, id); return nil }
func (m *memRepo) Transaction(_ context.Context, fn func(repository.BackgroundWorkerRepository) error) error {
	return fn(m)
}
func (m *memRepo) LockOwner(context.Context, string) error { return nil }

func memDeps(key bool) (Deps, *memRepo, *fakeAgent) {
	repo, ag := newMemRepo(), &fakeAgent{}
	d := createDeps(repo, nil)
	if key {
		d.SSOKey = testKey()
	}
	d.Agent = ag
	return d, repo, ag
}

func TestCreate_AppliesWithParams(t *testing.T) {
	d, repo, ag := memDeps(true)
	in := goodInput()
	in.Env = map[string]string{"TOKEN": secretValue}
	w, err := Create(context.Background(), d, "u1", in, true)
	require.NoError(t, err)
	require.Len(t, repo.rows, 1)
	require.NotContains(t, string(repo.rows[w.ID].EnvEnc), secretValue)
	p := ag.lastApply(t)
	require.Equal(t, w.ID, p.JobID)
	require.Equal(t, "alice", p.Username)
	require.Equal(t, []string{"php", "artisan", "queue:work", "--tries=3"}, p.Argv)
	require.Equal(t, map[string]string{"TOKEN": secretValue}, p.Env)
	require.True(t, p.Enabled)
	require.True(t, p.AllowShellScripts)
}

func TestCreate_HeldSavesRowAppliesDisabled(t *testing.T) {
	susp := owner(strp("p1"))
	susp.Suspended = true
	for name, mut := range map[string]func(*Deps){
		"suspended": func(d *Deps) { d.Users = fakeUsers{susp} },
		"contained": func(d *Deps) { d.Containments = fakeContain{row: &models.AccountContainment{Cron: true}} },
	} {
		t.Run(name, func(t *testing.T) {
			d, repo, ag := memDeps(false)
			mut(&d)
			w, err := Create(context.Background(), d, "u1", goodInput(), true)
			require.NoError(t, err)
			require.Len(t, repo.rows, 1)
			require.True(t, repo.rows[w.ID].Enabled, "the row keeps the owner's wish")
			require.False(t, ag.lastApply(t).Enabled, "the agent is told to keep it off")
		})
	}
}

func TestCreate_HoldReadErrorStoresNothing(t *testing.T) {
	d, repo, ag := memDeps(false)
	d.Containments = fakeContain{err: errLookupDown}
	_, err := Create(context.Background(), d, "u1", goodInput(), true)
	require.ErrorIs(t, err, errLookupDown)
	require.Empty(t, repo.rows)
	require.Empty(t, ag.calls)
}

func TestCreate_ApplyFailureKeepsRowAndScrubsLastError(t *testing.T) {
	d, repo, ag := memDeps(true)
	ag.fail = map[string]error{"worker.apply": errors.New("unit failed: TOKEN=" + secretValue + strings.Repeat("é", 800))}
	in := goodInput()
	in.Env = map[string]string{"TOKEN": secretValue}
	w, err := Create(context.Background(), d, "u1", in, true)
	require.ErrorIs(t, err, ErrAgentFailed)
	require.NotContains(t, err.Error(), secretValue)
	require.NotNil(t, w)
	row := repo.rows[w.ID]
	require.NotNil(t, row, "the row is kept")
	require.NotNil(t, row.LastError)
	require.NotContains(t, *row.LastError, secretValue)
	require.LessOrEqual(t, len(*row.LastError), 1024)
	require.True(t, strings.HasPrefix(*row.LastError, "unit failed: TOKEN=***"))

	// A later good apply clears it.
	ag.fail = nil
	_, err = Update(context.Background(), d, w.ID, Patch{RestartSec: intp(9)})
	require.NoError(t, err)
	require.Nil(t, repo.rows[w.ID].LastError)
}

func seed(t *testing.T, d Deps, env map[string]string) *models.BackgroundWorker {
	t.Helper()
	in := goodInput()
	in.Env = env
	w, err := Create(context.Background(), d, "u1", in, true)
	require.NoError(t, err)
	return w
}

func TestUpdate_EnvKeepReplaceClear(t *testing.T) {
	d, repo, ag := memDeps(true)
	w := seed(t, d, map[string]string{"TOKEN": secretValue})
	ctx := context.Background()

	_, err := Update(ctx, d, w.ID, Patch{RestartSec: intp(9)})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"TOKEN": secretValue}, ag.lastApply(t).Env, "env omitted keeps it")

	_, err = Update(ctx, d, w.ID, Patch{Env: map[string]string{"OTHER": "x"}})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"OTHER": "x"}, ag.lastApply(t).Env)
	require.Equal(t, 9, repo.rows[w.ID].RestartSec)
	require.Equal(t, []string{"php", "artisan", "queue:work", "--tries=3"}, repo.rows[w.ID].Argv, "command kept as stored argv")

	_, err = Update(ctx, d, w.ID, Patch{Env: map[string]string{}})
	require.NoError(t, err)
	require.Nil(t, repo.rows[w.ID].EnvEnc)
	require.Nil(t, ag.lastApply(t).Env)
}

func TestUpdate_GateOnEnabling(t *testing.T) {
	d, repo, ag := memDeps(false)
	w := seed(t, d, nil)
	ctx := context.Background()
	d.Packages = fakePkgs{&models.HostingPackage{SSHEnabled: false}}

	// Disabling never needs the gate, and the agent is told.
	_, err := Update(ctx, d, w.ID, Patch{Enabled: boolp(false)})
	require.NoError(t, err)
	require.False(t, repo.rows[w.ID].Enabled)
	require.False(t, ag.lastApply(t).Enabled)

	n := len(ag.calls)
	_, err = Update(ctx, d, w.ID, Patch{Enabled: boolp(true)})
	require.ErrorIs(t, err, ErrShellNotAllowed)
	require.False(t, repo.rows[w.ID].Enabled)
	require.Len(t, ag.calls, n, "nothing reaches the agent")
}

func TestUpdate_HoldReadErrorChangesNothing(t *testing.T) {
	d, repo, ag := memDeps(false)
	w := seed(t, d, nil)
	n := len(ag.calls)
	d.Containments = fakeContain{err: errLookupDown}
	_, err := Update(context.Background(), d, w.ID, Patch{RestartSec: intp(9)})
	require.ErrorIs(t, err, errLookupDown)
	require.Equal(t, 5, repo.rows[w.ID].RestartSec)
	require.Len(t, ag.calls, n)
}

func TestUpdate_PackageReadErrorAndConflictAndMissing(t *testing.T) {
	d, repo, _ := memDeps(false)
	w := seed(t, d, nil)
	ctx := context.Background()
	in := goodInput()
	in.Name = "other"
	_, err := Create(ctx, d, "u1", in, false)
	require.NoError(t, err)

	_, err = Update(ctx, d, w.ID, Patch{Name: strp("other")})
	require.ErrorIs(t, err, ErrNameTaken)
	require.Equal(t, "queue", repo.rows[w.ID].Name)

	_, err = Update(ctx, d, "nope", Patch{})
	require.ErrorIs(t, err, ErrWorkerNotFound)

	d.Packages = errPkgs{}
	_, err = Update(ctx, d, w.ID, Patch{RestartSec: intp(9)})
	require.ErrorIs(t, err, errLookupDown)
	require.Equal(t, 5, repo.rows[w.ID].RestartSec)
}

func TestDelete(t *testing.T) {
	d, repo, ag := memDeps(false)
	w := seed(t, d, nil)
	ctx := context.Background()

	ag.fail = map[string]error{"worker.remove": errors.New("systemd busy")}
	err := Delete(ctx, d, w.ID)
	require.ErrorIs(t, err, ErrAgentFailed)
	require.Contains(t, repo.rows, w.ID, "agent error: the row stays")

	ag.fail = nil
	require.NoError(t, Delete(ctx, d, w.ID))
	require.NotContains(t, repo.rows, w.ID)
	require.ErrorIs(t, Delete(ctx, d, w.ID), ErrWorkerNotFound)
}

func TestDelete_RowWhoseApplyNeverReachedTheHost(t *testing.T) {
	d, repo, ag := memDeps(false)
	ag.fail = map[string]error{"worker.apply": errors.New("agent down")}
	w, err := Create(context.Background(), d, "u1", goodInput(), true)
	require.ErrorIs(t, err, ErrAgentFailed)
	require.Contains(t, repo.rows, w.ID)

	// The agent answers success for a unit that is not there.
	ag.fail = nil
	require.NoError(t, Delete(context.Background(), d, w.ID))
	require.Empty(t, repo.rows)
	require.Equal(t, "worker.remove", ag.calls[len(ag.calls)-1].Method)
}

func TestRestart_GateAndHolds(t *testing.T) {
	ctx := context.Background()
	d, _, ag := memDeps(false)
	w := seed(t, d, nil)
	n := len(ag.calls)
	require.NoError(t, Restart(ctx, d, w))
	require.Equal(t, "worker.restart", ag.calls[n].Method)

	n = len(ag.calls)
	off, err := Update(ctx, d, w.ID, Patch{Enabled: boolp(false)})
	require.NoError(t, err)
	n = len(ag.calls)
	require.ErrorIs(t, Restart(ctx, d, off), ErrWorkerDisabled)
	_, err = Update(ctx, d, w.ID, Patch{Enabled: boolp(true)})
	require.NoError(t, err)
	n = len(ag.calls)

	susp := owner(strp("p1"))
	susp.Suspended = true
	ds := d
	ds.Users = fakeUsers{susp}
	require.ErrorIs(t, Restart(ctx, ds, w), ErrAccountSuspended)

	dc := d
	dc.Containments = fakeContain{row: &models.AccountContainment{Cron: true}}
	require.ErrorIs(t, Restart(ctx, dc, w), ErrAccountContained)

	de := d
	de.Containments = fakeContain{err: errLookupDown}
	require.ErrorIs(t, Restart(ctx, de, w), errLookupDown)

	dn := d
	dn.Packages = fakePkgs{&models.HostingPackage{SSHEnabled: false}}
	require.ErrorIs(t, Restart(ctx, dn, w), ErrShellNotAllowed)
	require.Len(t, ag.calls, n, "nothing reached the agent")
}

func TestLogsLinesBounds(t *testing.T) {
	d, _, ag := memDeps(false)
	w := seed(t, d, nil)
	for in, want := range map[int]int{0: 100, -3: 100, 7: 7, 500: 500, 501: 500} {
		_, err := Logs(context.Background(), d, w, in)
		require.NoError(t, err)
		require.Equal(t, want, ag.calls[len(ag.calls)-1].Params.(agentwire.WorkerLogsParams).Lines)
	}
}

func boolp(b bool) *bool { return &b }

func TestScrub_BoundedAndSinglePass(t *testing.T) {
	env := map[string]string{}
	for i := 0; i < 64; i++ {
		env["V"+strings.Repeat("A", i)] = "*"
	}
	env["TOKEN"] = secretValue
	out := scrub(strings.Repeat("*"+secretValue, 100000), env)
	require.LessOrEqual(t, len(out), 1024)
	require.NotContains(t, out, secretValue)

	// A value cut by the input cap leaves no fragment behind.
	big := strings.Repeat("x", scrubInputMax-10) + secretValue
	out = scrub(big, map[string]string{"TOKEN": secretValue})
	require.NotContains(t, out, secretValue[:5])

	// A longer value wins over one inside it.
	require.Equal(t, "a ***", scrub("a abcdef", map[string]string{"S": "abcdef", "T": "abc"}))
}
