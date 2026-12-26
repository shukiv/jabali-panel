package phppoolops_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ---- ResolveCreateTuning: the one create-side contract matrix both the HTTP
// handler and the CLI create route through (JAB-360 AC 4). ----

func TestResolveCreateTuning_Matrix(t *testing.T) {
	tests := []struct {
		name    string
		isAdmin bool
		in      phppoolops.CreateTuning
		wantOK  bool
		field   string
		// spot-checks on the resolved output (only asserted when wantOK)
		mode        string
		maxChildren uint32
		idle        uint32
	}{
		{
			name: "defaults fill mode/max_children/idle", isAdmin: false,
			in:     phppoolops.CreateTuning{},
			wantOK: true, mode: "ondemand", maxChildren: 20, idle: 60,
		},
		{
			name: "user cap boundary 100 ok", isAdmin: false,
			in:     phppoolops.CreateTuning{PmMaxChildren: 100},
			wantOK: true, mode: "ondemand", maxChildren: 100, idle: 60,
		},
		{
			name: "user cap rejects 101", isAdmin: false,
			in:     phppoolops.CreateTuning{PmMaxChildren: 101},
			wantOK: false, field: "pm_max_children_too_high",
		},
		{
			name: "admin allows 500 (above user cap)", isAdmin: true,
			in:     phppoolops.CreateTuning{PmMaxChildren: 500},
			wantOK: true, mode: "ondemand", maxChildren: 500, idle: 60,
		},
		{
			name: "admin cap rejects 2001", isAdmin: true,
			in:     phppoolops.CreateTuning{PmMaxChildren: 2001},
			wantOK: false, field: "pm_max_children_too_high",
		},
		{
			name: "invalid pm_mode", isAdmin: true,
			in:     phppoolops.CreateTuning{PmMode: "turbo"},
			wantOK: false, field: "invalid_pm_mode",
		},
		{
			name: "idle timeout ceiling exceeded", isAdmin: true,
			in:     phppoolops.CreateTuning{ProcessIdleTimeoutSeconds: phppoolops.MaxIdleTimeoutSec + 1},
			wantOK: false, field: "process_idle_timeout_too_high",
		},
		{
			name: "pm_max_requests ceiling exceeded", isAdmin: true,
			in:     phppoolops.CreateTuning{PmMaxRequests: phppoolops.MaxRequestsCap + 1},
			wantOK: false, field: "pm_tuning_invalid",
		},
		{
			name: "request_terminate ceiling exceeded", isAdmin: true,
			in:     phppoolops.CreateTuning{RequestTerminateTimeoutSeconds: phppoolops.MaxTerminateSec + 1},
			wantOK: false, field: "pm_tuning_invalid",
		},
		{
			name: "dynamic ordering invalid (start > max_spare)", isAdmin: true,
			in:     phppoolops.CreateTuning{PmMode: "dynamic", PmMaxChildren: 2, PmStartServers: 5},
			wantOK: false, field: "pm_tuning_invalid",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, msg, field, ok := phppoolops.ResolveCreateTuning(tc.isAdmin, tc.in)
			assert.Equal(t, tc.wantOK, ok)
			if tc.wantOK {
				assert.Empty(t, field)
				assert.Empty(t, msg)
				assert.Equal(t, tc.mode, out.PmMode)
				assert.Equal(t, tc.maxChildren, out.PmMaxChildren)
				assert.Equal(t, tc.idle, out.ProcessIdleTimeoutSeconds)
			} else {
				assert.Equal(t, tc.field, field, "field key")
				assert.NotEmpty(t, msg, "a client detail message")
			}
		})
	}
}

// TestResolveCreateTuning_DynamicFillsDefaults: dynamic mode with only
// max_children set fills start/min-spare/max-spare within the FPM ordering.
func TestResolveCreateTuning_DynamicFillsDefaults(t *testing.T) {
	out, _, _, ok := phppoolops.ResolveCreateTuning(true, phppoolops.CreateTuning{PmMode: "dynamic", PmMaxChildren: 10})
	require.True(t, ok)
	assert.Equal(t, uint32(3), out.PmMaxSpareServers)
	assert.Equal(t, uint32(2), out.PmStartServers)
	assert.Equal(t, uint32(1), out.PmMinSpareServers)
	assert.True(t, out.PmMinSpareServers <= out.PmStartServers &&
		out.PmStartServers <= out.PmMaxSpareServers &&
		out.PmMaxSpareServers <= out.PmMaxChildren)
}

// ---- ReconcileViaAgent: slug/additive + full payload parity ----

type fakeAgent struct {
	command string
	params  map[string]any
	err     error
}

func (f *fakeAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	f.command = command
	if m, ok := params.(map[string]any); ok {
		f.params = m
	}
	return nil, f.err
}

type fakeUsers struct {
	repository.UserRepository
	user *models.User
}

func (f *fakeUsers) FindByID(_ context.Context, _ string) (*models.User, error) { return f.user, nil }

type fakeOverrides struct {
	repository.PHPPoolIniOverrideRepository
	list []models.PHPPoolIniOverride
}

func (f *fakeOverrides) ListByPool(_ context.Context, _ string) ([]models.PHPPoolIniOverride, error) {
	return f.list, nil
}

type setStatusCall struct {
	status  string
	lastErr *string
}

type fakePools struct {
	repository.PHPPoolRepository
	list     []models.PHPPool
	statuses []setStatusCall
}

func (f *fakePools) ListByUserID(_ context.Context, _ string) ([]models.PHPPool, error) {
	return f.list, nil
}

func (f *fakePools) FindByID(_ context.Context, id string) (*models.PHPPool, error) {
	for i := range f.list {
		if f.list[i].ID == id {
			return &f.list[i], nil
		}
	}
	return nil, repository.ErrNotFound
}

// Update is the terminal status write ReconcileViaAgent makes (whole row, as
// the HTTP reconcile it replaces always did) — capture the status + last_error.
func (f *fakePools) Update(_ context.Context, p *models.PHPPool) error {
	f.statuses = append(f.statuses, setStatusCall{status: p.Status, lastErr: p.LastError})
	return nil
}

type fakePackages struct {
	repository.PackageRepository
	pkg *models.HostingPackage
}

func (f *fakePackages) FindByID(_ context.Context, _ string) (*models.HostingPackage, error) {
	return f.pkg, nil
}

func username(s string) *string { return &s }

func pkgID(s string) *string { return &s }

// GH #1422: the settings/version reconcile path must carry the GH #402 exec
// opt-out. An exec-enabled package sends disable_functions=""; anything else
// (flag off, no package, or — the fail-closed case — no Packages wiring) MUST
// leave the key ABSENT so the agent keeps the #401 command-exec lockdown.
func TestReconcileViaAgent_DisableFunctionsByPackage(t *testing.T) {
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.3", PmMode: "ondemand"}
	pkgRef := "pkg-1"
	execUser := func() *models.User {
		return &models.User{ID: "U1", Username: username("alice"), PackageID: pkgID(pkgRef)}
	}

	t.Run("exec-enabled package sends empty opt-out", func(t *testing.T) {
		ag := &fakeAgent{}
		err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
			Agent:     ag,
			Users:     &fakeUsers{user: execUser()},
			Overrides: &fakeOverrides{},
			Pools:     &fakePools{list: []models.PHPPool{pool}},
			Packages:  &fakePackages{pkg: &models.HostingPackage{ID: pkgRef, PHPExecEnabled: true}},
		}, pool)
		require.NoError(t, err)
		v, ok := ag.params["disable_functions"]
		require.True(t, ok, "exec-enabled package must send the disable_functions key")
		assert.Equal(t, "", v, "exec-enabled package opts out with an empty value")
	})

	t.Run("non-exec package omits the key", func(t *testing.T) {
		ag := &fakeAgent{}
		err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
			Agent:     ag,
			Users:     &fakeUsers{user: execUser()},
			Overrides: &fakeOverrides{},
			Pools:     &fakePools{list: []models.PHPPool{pool}},
			Packages:  &fakePackages{pkg: &models.HostingPackage{ID: pkgRef, PHPExecEnabled: false}},
		}, pool)
		require.NoError(t, err)
		_, ok := ag.params["disable_functions"]
		assert.False(t, ok, "a non-exec package must NOT send the key (agent applies its safe default)")
	})

	t.Run("nil Packages is fail-closed", func(t *testing.T) {
		ag := &fakeAgent{}
		err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
			Agent:     ag,
			Users:     &fakeUsers{user: execUser()}, // package set, but no repo to resolve it
			Overrides: &fakeOverrides{},
			Pools:     &fakePools{list: []models.PHPPool{pool}},
			// Packages omitted on purpose.
		}, pool)
		require.NoError(t, err)
		_, ok := ag.params["disable_functions"]
		assert.False(t, ok, "missing Packages wiring must never lift the lockdown")
	})
}

func TestReconcileViaAgent_DefaultPool_UsesBareUsernameSlug(t *testing.T) {
	ag := &fakeAgent{}
	pool := models.PHPPool{
		ID: "P1", UserID: "U1", PHPVersion: "8.3", PmMode: "ondemand",
		PmMaxChildren: 25, ProcessIdleTimeoutSeconds: 60, PmStartServers: 2,
		PmMinSpareServers: 1, PmMaxSpareServers: 3, PmMaxRequests: 500,
		RequestTerminateTimeoutSeconds: 30, SlowlogTimeoutSeconds: 10,
		ExtraExtensions: models.StringList{"redis"}, XdebugEnabled: true,
	}
	pools := &fakePools{list: []models.PHPPool{pool}} // pool is the user's only/first → default

	err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
		Agent:     ag,
		Users:     &fakeUsers{user: &models.User{ID: "U1", Username: username("alice")}},
		Overrides: &fakeOverrides{},
		Pools:     pools,
	}, pool)
	require.NoError(t, err)

	assert.Equal(t, "php.pool.apply", ag.command)
	assert.Equal(t, "alice", ag.params["slug"], "default pool keeps the bare username slug")
	assert.Equal(t, false, ag.params["additive"])
	// The full pm.* + slowlog + extensions + xdebug model must be on the wire —
	// the exact fields the CLI's old hand-copied reconcile dropped.
	assert.Equal(t, uint32(2), ag.params["pm_start_servers"])
	assert.Equal(t, uint32(1), ag.params["pm_min_spare_servers"])
	assert.Equal(t, uint32(3), ag.params["pm_max_spare_servers"])
	assert.Equal(t, uint32(500), ag.params["pm_max_requests"])
	assert.Equal(t, uint32(30), ag.params["request_terminate_timeout_seconds"])
	assert.Equal(t, uint32(10), ag.params["slowlog_timeout_seconds"])
	assert.Equal(t, []string{"redis"}, ag.params["extra_extensions"])
	assert.Equal(t, true, ag.params["xdebug_enabled"])
	require.Len(t, pools.statuses, 1)
	assert.Equal(t, "ready", pools.statuses[0].status)
	assert.Nil(t, pools.statuses[0].lastErr)
}

// TestReconcileViaAgent_NonDefaultPool_UsesVersionedSlug is the load-bearing
// bug JAB-360 fixes: a mutation on a per-version (non-default) pool must apply
// to that pool's own versioned socket, not the user's default one. The CLI's
// old reconcile sent no slug at all.
func TestReconcileViaAgent_NonDefaultPool_UsesVersionedSlug(t *testing.T) {
	ag := &fakeAgent{}
	def := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.1"}
	target := models.PHPPool{ID: "P2", UserID: "U1", PHPVersion: "8.2", PmMode: "ondemand"}
	pools := &fakePools{list: []models.PHPPool{def, target}} // first (created_at ASC) is P1 → target is NOT default

	err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
		Agent:     ag,
		Users:     &fakeUsers{user: &models.User{ID: "U1", Username: username("alice")}},
		Overrides: &fakeOverrides{},
		Pools:     pools,
	}, target)
	require.NoError(t, err)
	assert.Equal(t, "alice-php8.2", ag.params["slug"], "per-version pool applies to its own socket")
	assert.Equal(t, true, ag.params["additive"])
}

// TestReconcileViaAgent_OverridesSplitByKind: value vs flag overrides land in
// the right agent bucket.
func TestReconcileViaAgent_OverridesSplitByKind(t *testing.T) {
	ag := &fakeAgent{}
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.3", PmMode: "ondemand"}
	err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
		Agent: ag,
		Users: &fakeUsers{user: &models.User{ID: "U1", Username: username("alice")}},
		Overrides: &fakeOverrides{list: []models.PHPPoolIniOverride{
			{Directive: "memory_limit", Value: "256M", Kind: "value"},
			{Directive: "display_errors", Value: "off", Kind: "flag"},
		}},
		Pools: &fakePools{list: []models.PHPPool{pool}},
	}, pool)
	require.NoError(t, err)
	assert.Equal(t, []map[string]string{{"name": "memory_limit", "value": "256M"}}, ag.params["admin_values"])
	assert.Equal(t, []map[string]string{{"name": "display_errors", "value": "off"}}, ag.params["admin_flags"])
}

// TestReconcileViaAgent_AgentError_SetsErrorStatus: a failed apply returns the
// agent error and records status=error so the caller (CLI) can surface it.
func TestReconcileViaAgent_AgentError_SetsErrorStatus(t *testing.T) {
	agentErr := errors.New("socket down")
	ag := &fakeAgent{err: agentErr}
	pool := models.PHPPool{ID: "P1", UserID: "U1", PHPVersion: "8.3", PmMode: "ondemand"}
	pools := &fakePools{list: []models.PHPPool{pool}}
	err := phppoolops.ReconcileViaAgent(phppoolops.ReconcileDeps{
		Agent:     ag,
		Users:     &fakeUsers{user: &models.User{ID: "U1", Username: username("alice")}},
		Overrides: &fakeOverrides{},
		Pools:     pools,
	}, pool)
	require.ErrorIs(t, err, agentErr)
	require.Len(t, pools.statuses, 1)
	assert.Equal(t, "error", pools.statuses[0].status)
	require.NotNil(t, pools.statuses[0].lastErr)
	assert.Contains(t, *pools.statuses[0].lastErr, "socket down")
}

// ---- SplitIniOverrides: the single override-partition helper both the sweep
// (reconciler.applyPHPPool) and the save path (ReconcileViaAgent) build params
// from, so they can never drift (GH #1550). ----

func TestSplitIniOverrides(t *testing.T) {
	values, flags := phppoolops.SplitIniOverrides([]models.PHPPoolIniOverride{
		{Directive: "memory_limit", Value: "256M", Kind: "value"},
		{Directive: "display_errors", Value: "On", Kind: "flag"},
		{Directive: "upload_max_filesize", Value: "64M", Kind: "value"},
	})
	assert.Equal(t, []map[string]string{
		{"name": "memory_limit", "value": "256M"},
		{"name": "upload_max_filesize", "value": "64M"},
	}, values)
	// The agent takes a flag only as lowercase on/off (GH #2698).
	assert.Equal(t, []map[string]string{
		{"name": "display_errors", "value": "on"},
	}, flags)
}

// GH #2698 follow-up: the agent refuses the whole pool apply for one row it
// does not accept, so a stored row is sent the way the panel saves it today
// (opcache.enable "On" as kind value becomes the flag "on") and a row the agent
// would refuse is left out, keeping the others.
func TestSplitIniOverrides_NormalisesAndDropsRefusedRows(t *testing.T) {
	values, flags := phppoolops.SplitIniOverrides([]models.PHPPoolIniOverride{
		{ID: "o1", PoolID: "p1", Directive: "opcache.enable", Value: "On", Kind: "value"},
		{ID: "o2", PoolID: "p1", Directive: "opcache.memory_consumption", Value: "512", Kind: "value"},
		{ID: "o3", PoolID: "p1", Directive: "unknown.directive", Value: "1", Kind: "value"},
		{ID: "o4", PoolID: "p1", Directive: "open_basedir", Value: "/", Kind: "value"},
		{ID: "o5", PoolID: "p1", Directive: "opcache.max_accelerated_files", Value: "50000; x", Kind: "value"},
		{ID: "o6", PoolID: "p1", Directive: "opcache.file_cache", Value: "on", Kind: "value"},
		{ID: "o7", PoolID: "p1", Directive: "log_errors", Value: "maybe", Kind: "flag"},
	})
	assert.Equal(t, []map[string]string{
		{"name": "opcache.memory_consumption", "value": "512"},
		{"name": "opcache.file_cache", "value": "on"},
	}, values)
	assert.Equal(t, []map[string]string{
		{"name": "opcache.enable", "value": "on"},
	}, flags)
}

func TestSplitIniOverrides_Empty(t *testing.T) {
	values, flags := phppoolops.SplitIniOverrides(nil)
	// Non-nil empty slices — the agent ranges over them, so nil would be fine
	// too, but empty non-nil keeps the JSON shape stable ([] not null).
	require.NotNil(t, values)
	require.NotNil(t, flags)
	assert.Empty(t, values)
	assert.Empty(t, flags)
}

// ValidIniOverrideValue is the value check both override doors share.
func TestValidIniOverrideValue(t *testing.T) {
	for _, tc := range []struct {
		kind, in, want string
		ok             bool
	}{
		{"value", "256M", "256M", true},
		{"value", "Europe/Berlin", "Europe/Berlin", true},
		{"value", "", "", true},
		{"value", "256M\nphp_admin_value[open_basedir] = /", "", false},
		{"value", "256M\r", "", false},
		{"value", "256M\x00", "", false},
		{"value", "a\tb", "", false},
		{"value", "a\x7fb", "", false},
		{"value", strings.Repeat("é", 255), strings.Repeat("é", 255), true},
		{"value", strings.Repeat("x", 256), "", false},
		{"flag", "on", "on", true},
		{"flag", " Off ", "off", true},
		{"flag", "ON", "on", true},
		{"flag", "1", "", false},
		{"flag", "yes", "", false},
		{"flag", "on\n", "on", true},
		{"flag", "", "", false},
	} {
		got, problem := phppoolops.ValidIniOverrideValue(tc.kind, tc.in)
		if (problem == "") != tc.ok || got != tc.want {
			t.Errorf("ValidIniOverrideValue(%q, %q) = %q, %q; want %q ok=%v", tc.kind, tc.in, got, problem, tc.want, tc.ok)
		}
	}
}

// ValidIniOverride takes opcache.file_cache only as kind value, on or off
// (stored lowercase); every other directive is checked as before.
func TestValidIniOverride(t *testing.T) {
	for _, tc := range []struct {
		directive, kind, in, want string
		ok                        bool
	}{
		{"opcache.file_cache", "value", "on", "on", true},
		{"opcache.file_cache", "value", "ON", "on", true},
		{"opcache.file_cache", "value", "off", "off", true},
		{"opcache.file_cache", "value", " Off ", "off", true},
		{"opcache.file_cache", "value", "/var/x", "", false},
		{"opcache.file_cache", "value", "/var/cache/jabali/opcache/alice", "", false},
		{"opcache.file_cache", "value", "1", "", false},
		{"opcache.file_cache", "value", "", "", false},
		{"opcache.file_cache", "value", "on;x", "", false},
		{"opcache.file_cache", "flag", "on", "", false},
		{"opcache.file_cache", "", "on", "", false},
	} {
		kind, got, problem := phppoolops.ValidIniOverride(tc.directive, tc.kind, tc.in)
		if (problem == "") != tc.ok || got != tc.want || (tc.ok && kind != "value") {
			t.Errorf("ValidIniOverride(%q, %q, %q) = %q, %q, %q; want value, %q ok=%v", tc.directive, tc.kind, tc.in, kind, got, problem, tc.want, tc.ok)
		}
	}
	// Any other directive: exactly ValidIniOverrideValue.
	for _, tc := range []struct{ directive, kind, in string }{
		{"memory_limit", "value", "256M"},
		{"memory_limit", "value", "/var/x"},
		{"memory_limit", "value", "256M\nx"},
		{"memory_limit", "value", strings.Repeat("x", 256)},
		{"display_errors", "flag", "ON"},
		{"display_errors", "flag", "1"},
		{"opcache.jit", "value", "tracing"},
	} {
		kind, got, problem := phppoolops.ValidIniOverride(tc.directive, tc.kind, tc.in)
		wantGot, wantProblem := phppoolops.ValidIniOverrideValue(tc.kind, tc.in)
		if got != wantGot || problem != wantProblem || (problem == "" && kind != tc.kind) {
			t.Errorf("ValidIniOverride(%q, %q, %q) = %q, %q, %q; want %q, %q, %q", tc.directive, tc.kind, tc.in, kind, got, problem, tc.kind, wantGot, wantProblem)
		}
	}
}

// GH #2698 follow-up: the directive is checked too. A directive the agent
// does not know, or one it forbids, is refused and named; an on/off flag given
// as kind value with a boolean word becomes the flag; a startup OPcache value
// must match its pattern.
func TestValidIniOverride_Directive(t *testing.T) {
	for _, tc := range []struct {
		directive, kind, in string
		wantKind, want      string
		problem             string // "" = ok; else a substring of the problem
	}{
		{"opcache.enable", "value", "On", "flag", "on", ""},
		{"opcache.enable", "value", "1", "flag", "on", ""},
		{"opcache.enable", "value", " TRUE ", "flag", "on", ""},
		{"opcache.enable", "value", "yes", "flag", "on", ""},
		{"opcache.enable", "value", "Off", "flag", "off", ""},
		{"opcache.enable", "value", "0", "flag", "off", ""},
		{"opcache.enable", "value", "false", "flag", "off", ""},
		{"opcache.enable", "value", "no", "flag", "off", ""},
		{"opcache.enable", "value", "maybe", "", "", "opcache.enable"},
		{"opcache.enable", "flag", "on", "flag", "on", ""},
		{"opcache.enable", "flag", "maybe", "", "", "'on' or 'off'"},
		{"opcache.enable", "flag", "1", "", "", "'on' or 'off'"},
		{"display_errors", "value", "On", "flag", "on", ""},
		{"unknown.directive", "value", "1", "", "", "unknown.directive"},
		{"unknown.directive", "flag", "on", "", "", "unknown.directive"},
		{"open_basedir", "value", "/", "", "", "open_basedir"},
		{"disable_functions", "value", "", "", "", "disable_functions"},
		{"zend_extension", "value", "x.so", "", "", "zend_extension"},
		{"", "value", "1", "", "", "directive"},
		{"memory_limit", "flag", "on", "", "", "memory_limit"},
		{"memory_limit", "admin", "256M", "", "", "kind"},
		{"opcache.memory_consumption", "value", "512", "value", "512", ""},
		{"opcache.memory_consumption", "value", "512M", "value", "512M", ""},
		{"opcache.memory_consumption", "value", "1G", "", "", "number of megabytes"},
		{"opcache.memory_consumption", "value", "512; x", "", "", "opcache.memory_consumption"},
		{"opcache.max_accelerated_files", "value", "50000", "value", "50000", ""},
		{"opcache.max_accelerated_files", "value", "50000K", "", "", "opcache.max_accelerated_files"},
		{"opcache.jit_buffer_size", "value", "256M", "value", "256M", ""},
		{"opcache.jit", "value", "tracing\nx=1", "", "", "control characters"},
		{"memory_limit", "value", "256M\x00", "", "", "control characters"},
		{"opcache.file_cache", "value", "On", "value", "on", ""},
		{"opcache.file_cache", "flag", "on", "", "", "kind 'value'"},
	} {
		kind, got, problem := phppoolops.ValidIniOverride(tc.directive, tc.kind, tc.in)
		if tc.problem == "" {
			if problem != "" || kind != tc.wantKind || got != tc.want {
				t.Errorf("ValidIniOverride(%q, %q, %q) = %q, %q, %q; want %q, %q", tc.directive, tc.kind, tc.in, kind, got, problem, tc.wantKind, tc.want)
			}
			continue
		}
		if !strings.Contains(problem, tc.problem) || kind != "" || got != "" {
			t.Errorf("ValidIniOverride(%q, %q, %q) = %q, %q, %q; want a problem naming %q", tc.directive, tc.kind, tc.in, kind, got, problem, tc.problem)
		}
	}
}

type listErrPools struct{ fakePools }

func (listErrPools) ListByUserID(context.Context, string) ([]models.PHPPool, error) {
	return nil, errors.New("db down")
}

// The earliest pool is the default (slug == username); any other gets its
// versioned slug; without the list the slug is unknown, never guessed.
func TestRemoveSlug(t *testing.T) {
	def := models.PHPPool{ID: "p84", UserID: "u1", PHPVersion: "8.4"}
	ver := models.PHPPool{ID: "p83", UserID: "u1", PHPVersion: "8.3"}
	pools := &fakePools{list: []models.PHPPool{def, ver}}
	for _, tc := range []struct {
		pool models.PHPPool
		want string
	}{{def, "alice"}, {ver, "alice-php8.3"}} {
		got, err := phppoolops.RemoveSlug(context.Background(), pools, "alice", &tc.pool)
		if err != nil || got != tc.want {
			t.Errorf("pool %s: got %q, %v; want %q", tc.pool.ID, got, err, tc.want)
		}
	}
	if got, err := phppoolops.RemoveSlug(context.Background(), &fakePools{}, "alice", &ver); err == nil {
		t.Errorf("no pools: got %q, want an error", got)
	}
	if got, err := phppoolops.RemoveSlug(context.Background(), listErrPools{}, "alice", &ver); err == nil {
		t.Errorf("list error: got %q, want an error", got)
	}
}
