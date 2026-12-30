package workerops

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func applies(ag *fakeAgent) []agentwire.WorkerApplyParams {
	var out []agentwire.WorkerApplyParams
	for _, c := range ag.calls {
		if c.Method == "worker.apply" {
			out = append(out, c.Params.(agentwire.WorkerApplyParams))
		}
	}
	return out
}

func enabledApplies(ag *fakeAgent) int {
	n := 0
	for _, p := range applies(ag) {
		if p.Enabled {
			n++
		}
	}
	return n
}

func twoWorkers(t *testing.T, d Deps) []*models.BackgroundWorker {
	t.Helper()
	ctx := context.Background()
	a, err := Create(ctx, d, "u1", goodInput(), true)
	require.NoError(t, err)
	in := goodInput()
	in.Name = "second"
	b, err := Create(ctx, d, "u1", in, true)
	require.NoError(t, err)
	return []*models.BackgroundWorker{a, b}
}

func TestHoldWorkers_AppliesEveryRowDisabled(t *testing.T) {
	d, repo, ag := memDeps(false)
	rows := twoWorkers(t, d)
	ag.calls = nil
	require.Empty(t, HoldWorkers(context.Background(), d, "u1", "alice"))
	got := applies(ag)
	require.Len(t, got, 2)
	for _, p := range got {
		require.False(t, p.Enabled)
		require.Equal(t, "alice", p.Username)
	}
	for _, w := range rows {
		require.True(t, repo.rows[w.ID].Enabled, "the row keeps its enabled flag")
	}
}

func TestHoldWorkers_WarnsAndKeepsGoing(t *testing.T) {
	d, _, ag := memDeps(false)
	twoWorkers(t, d)
	ag.calls = nil
	ag.fail = map[string]error{"worker.apply": errLookupDown}
	warns := HoldWorkers(context.Background(), d, "u1", "alice")
	require.Len(t, warns, 2)
	require.Len(t, applies(ag), 2, "a failing row does not stop the others")
}

func holdAlls(ag *fakeAgent) []agentwire.WorkerUserParams {
	var out []agentwire.WorkerUserParams
	for _, c := range ag.calls {
		if c.Method == "worker.hold_all" {
			out = append(out, c.Params.(agentwire.WorkerUserParams))
		}
	}
	return out
}

// Suspending an account stops all its background workers at once: the one
// worker.hold_all goes out before any per-row worker.apply.
func TestHoldWorkers_HoldAllComesBeforeEveryApply(t *testing.T) {
	d, _, ag := memDeps(false)
	twoWorkers(t, d)
	ag.calls = nil
	require.Empty(t, HoldWorkers(context.Background(), d, "u1", "alice"))
	var methods []string
	for _, c := range ag.calls {
		methods = append(methods, c.Method)
	}
	require.Equal(t, []string{"worker.hold_all", "worker.apply", "worker.apply"}, methods)
	require.Equal(t, []agentwire.WorkerUserParams{{Username: "alice"}}, holdAlls(ag))
}

func TestHoldWorkers_HoldAllFailureWarnsAndStillAppliesEveryRow(t *testing.T) {
	d, _, ag := memDeps(false)
	twoWorkers(t, d)
	ag.calls = nil
	ag.fail = map[string]error{"worker.hold_all": errors.New("2 of 2 units still running")}
	warns := HoldWorkers(context.Background(), d, "u1", "alice")
	require.Equal(t, []string{"worker_hold_all_failed: 2 of 2 units still running"}, warns)
	require.Len(t, applies(ag), 2)
	for _, p := range applies(ag) {
		require.False(t, p.Enabled)
	}
}

// listErrRepo fails the rows read; everything else is the memory repo.
type listErrRepo struct{ *memRepo }

func (listErrRepo) ListByUserID(context.Context, string) ([]*models.BackgroundWorker, error) {
	return nil, errLookupDown
}

// The agent lists the units itself: a failed rows read still stops them.
func TestHoldWorkers_RowsReadFailureStillHoldsAll(t *testing.T) {
	d, repo, ag := memDeps(false)
	d.Workers = listErrRepo{repo}
	warns := HoldWorkers(context.Background(), d, "u1", "alice")
	require.Equal(t, []agentwire.WorkerUserParams{{Username: "alice"}}, holdAlls(ag))
	require.Len(t, warns, 1)
	require.Contains(t, warns[0], "worker_hold_failed")
}

func TestHoldAllIfHeld(t *testing.T) {
	susp := owner(strp("p1"))
	susp.Suspended = true
	for name, tc := range map[string]struct {
		mut  func(*Deps)
		want int
	}{
		"released":         {func(*Deps) {}, 0},
		"suspended":        {func(d *Deps) { d.Users = fakeUsers{susp} }, 1},
		"contained":        {func(d *Deps) { d.Containments = fakeContain{row: &models.AccountContainment{Cron: true}} }, 1},
		"hold unreadable":  {func(d *Deps) { d.Containments = fakeContain{err: errLookupDown} }, 1},
		"owner unreadable": {func(d *Deps) { d.Users = errUsers{} }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			d, _, ag := memDeps(false)
			tc.mut(&d)
			require.NoError(t, HoldAllIfHeld(context.Background(), d, "u1", "alice"))
			require.Len(t, holdAlls(ag), tc.want)
		})
	}
	require.ErrorIs(t, HoldAllIfHeld(context.Background(), Deps{}, "u1", "alice"), ErrDeps)
}

func TestReleaseWorkers(t *testing.T) {
	susp := owner(strp("p1"))
	susp.Suspended = true
	for name, tc := range map[string]struct {
		mut  func(*Deps)
		want int
	}{
		"free":            {func(*Deps) {}, 2},
		"still suspended": {func(d *Deps) { d.Users = fakeUsers{susp} }, 0},
		"still contained": {func(d *Deps) { d.Containments = fakeContain{row: &models.AccountContainment{Cron: true}} }, 0},
		"hold unreadable": {func(d *Deps) { d.Containments = fakeContain{err: errLookupDown} }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			d, _, ag := memDeps(false)
			twoWorkers(t, d)
			tc.mut(&d)
			ag.calls = nil
			warns := ReleaseWorkers(context.Background(), d, "u1")
			require.Equal(t, tc.want, enabledApplies(ag))
			if name == "hold unreadable" {
				require.NotEmpty(t, warns)
				require.Len(t, applies(ag), 2, "a read error sends a disabled apply")
			}
		})
	}
}

func TestHoldAndReleaseNeedWiring(t *testing.T) {
	require.Equal(t, []string{"worker_hold_skipped: not wired"}, HoldWorkers(context.Background(), Deps{}, "u1", "alice"))
	require.Equal(t, []string{"worker_release_skipped: not wired"}, ReleaseWorkers(context.Background(), Deps{}, "u1"))
}

func TestConverge_SendsOnlyWhatChanged(t *testing.T) {
	d, repo, ag := memDeps(false)
	w := seed(t, d, nil)
	ctx := context.Background()
	st := OwnerState{Username: "alice", AllowShell: true}
	ag.calls = nil

	// Create already sent exactly these params: a pass sends nothing.
	applied, err := Converge(ctx, d, w, st, true)
	require.NoError(t, err)
	require.False(t, applied)
	require.Empty(t, ag.calls)

	// Not on the host list: sent again.
	applied, err = Converge(ctx, d, w, st, false)
	require.NoError(t, err)
	require.True(t, applied)
	require.Len(t, applies(ag), 1)

	// A changed row: one apply, then quiet.
	repo.rows[w.ID].RestartSec = 9
	applied, _ = Converge(ctx, d, w, st, true)
	require.True(t, applied)
	applied, _ = Converge(ctx, d, w, st, true)
	require.False(t, applied)
	require.Len(t, applies(ag), 2)

	// The gate flipping off (the package loses SSH) turns the unit off, once.
	d.Packages = fakePkgs{&models.HostingPackage{SSHEnabled: false}}
	applied, _ = Converge(ctx, d, w, OwnerState{Username: "alice"}, true)
	require.True(t, applied)
	require.False(t, applies(ag)[2].Enabled)
	applied, _ = Converge(ctx, d, w, OwnerState{Username: "alice"}, true)
	require.False(t, applied)
	d.Packages = fakePkgs{&models.HostingPackage{SSHEnabled: true, MaxBackgroundWorkers: 10}}

	// A failed apply is retried.
	ag.fail = map[string]error{"worker.apply": errLookupDown}
	_, err = Converge(ctx, d, w, st, true)
	require.ErrorIs(t, err, ErrAgentFailed)
	ag.fail = nil
	applied, err = Converge(ctx, d, w, st, true)
	require.NoError(t, err)
	require.True(t, applied)

	// A row deleted since the pass listed it is left alone.
	delete(repo.rows, w.ID)
	ag.calls = nil
	applied, err = Converge(ctx, d, w, st, false)
	require.NoError(t, err)
	require.False(t, applied)
	require.Empty(t, ag.calls)
}

// A held account's stop goes out on every pass, whatever was sent before.
func TestConverge_HeldIsDisabledEveryPass(t *testing.T) {
	d, _, ag := memDeps(false)
	w := seed(t, d, nil)
	ag.calls = nil
	st := OwnerState{Username: "alice", AllowShell: true, Held: true}
	for i := 0; i < 2; i++ {
		applied, err := Converge(context.Background(), d, w, st, true)
		require.NoError(t, err)
		require.True(t, applied)
		require.False(t, ag.lastApply(t).Enabled)
	}
	require.Len(t, applies(ag), 2)
}

// A worker that must be off is stopped even when its env cannot be opened;
// one that would start is not.
func TestConverge_UnreadableEnvStillStops(t *testing.T) {
	d, repo, ag := memDeps(true)
	w := seed(t, d, map[string]string{"TOKEN": secretValue})
	d.SSOKey = nil // the key is gone: env_enc cannot be opened
	ag.calls = nil
	ctx := context.Background()

	_, err := Converge(ctx, d, w, OwnerState{Username: "alice", AllowShell: true}, true)
	require.Error(t, err, "would start: refused")
	require.Empty(t, ag.calls)

	applied, err := Converge(ctx, d, w, OwnerState{Username: "alice", AllowShell: true, Held: true}, true)
	require.NoError(t, err)
	require.True(t, applied)
	p := ag.lastApply(t)
	require.False(t, p.Enabled)
	require.Nil(t, p.Env)
	require.NotNil(t, repo.rows[w.ID].EnvEnc, "the row keeps its sealed env")
}
