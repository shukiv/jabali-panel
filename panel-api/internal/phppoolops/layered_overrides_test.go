package phppoolops_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
)

func ovr(dir, value, kind string) models.PHPPoolIniOverride {
	return models.PHPPoolIniOverride{ID: dir, PoolID: "P1", Directive: dir, Value: value, Kind: kind}
}

// A tenant row that did not come through the form (a restored backup) cannot
// size a pool past the flat limits when the administrator set nothing.
func TestEffectiveIniOverrides_FlatBoundsHold(t *testing.T) {
	got := phppoolops.EffectiveIniOverrides(nil, []models.PHPPoolIniOverride{
		ovr("opcache.memory_consumption", "99999", "value"),
		ovr("opcache.max_accelerated_files", "50", "value"),
		ovr("opcache.revalidate_freq", "99999", "value"),
		ovr("opcache.jit_buffer_size", "4096M", "value"),
		ovr("opcache.enable", "on", "flag"),
	})
	assert.Equal(t, []models.PHPPoolIniOverride{ovr("opcache.enable", "on", "flag")}, got)
	// With the administrator's value as the ceiling, a value above 512 is fine.
	got = phppoolops.EffectiveIniOverrides(
		[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "999", "value")},
		[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "600", "value")})
	assert.Equal(t, "600", got[0].Value)
}

func TestEffectiveIniOverrides(t *testing.T) {
	for _, tc := range []struct {
		name          string
		admin, tenant []models.PHPPoolIniOverride
		want          []models.PHPPoolIniOverride
	}{
		{"admin only", []models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "999", "value")}, nil,
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "999", "value")}},
		{"tenant only", nil, []models.PHPPoolIniOverride{ovr("opcache.enable", "on", "flag")},
			[]models.PHPPoolIniOverride{ovr("opcache.enable", "on", "flag")}},
		{"memory: tenant lower wins", []models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "999", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "600", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "600", "value")}},
		{"memory: admin lowered below tenant, admin wins", []models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "256", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "600", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "256", "value")}},
		{"memory: admin saved with an M suffix", []models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "384M", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "128", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "128", "value")}},
		{"files: tenant lower wins", []models.PHPPoolIniOverride{ovr("opcache.max_accelerated_files", "100000", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.max_accelerated_files", "50000", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.max_accelerated_files", "50000", "value")}},
		{"files: admin lowered below tenant, admin wins", []models.PHPPoolIniOverride{ovr("opcache.max_accelerated_files", "20000", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.max_accelerated_files", "50000", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.max_accelerated_files", "20000", "value")}},
		{"jit buffer: tenant lower wins", []models.PHPPoolIniOverride{ovr("opcache.jit_buffer_size", "128M", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.jit_buffer_size", "64M", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.jit_buffer_size", "64M", "value")}},
		{"jit buffer: admin lowered below tenant, admin wins", []models.PHPPoolIniOverride{ovr("opcache.jit_buffer_size", "32M", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.jit_buffer_size", "64M", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.jit_buffer_size", "32M", "value")}},
		{"enable: admin wins", []models.PHPPoolIniOverride{ovr("opcache.enable", "on", "flag")},
			[]models.PHPPoolIniOverride{ovr("opcache.enable", "off", "flag")},
			[]models.PHPPoolIniOverride{ovr("opcache.enable", "on", "flag")}},
		{"validate_timestamps: admin wins", []models.PHPPoolIniOverride{ovr("opcache.validate_timestamps", "off", "flag")},
			[]models.PHPPoolIniOverride{ovr("opcache.validate_timestamps", "on", "flag")},
			[]models.PHPPoolIniOverride{ovr("opcache.validate_timestamps", "off", "flag")}},
		{"revalidate_freq: admin wins even when higher", []models.PHPPoolIniOverride{ovr("opcache.revalidate_freq", "600", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.revalidate_freq", "2", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.revalidate_freq", "600", "value")}},
		{"jit: admin wins", []models.PHPPoolIniOverride{ovr("opcache.jit", "off", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.jit", "tracing", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.jit", "off", "value")}},
		{"an unreadable admin size keeps the admin row", []models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "lots", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "128", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "lots", "value")}},
		{"order: admin first, then tenant-only sorted",
			[]models.PHPPoolIniOverride{ovr("upload_max_filesize", "64M", "value"), ovr("opcache.jit", "off", "value")},
			[]models.PHPPoolIniOverride{ovr("opcache.revalidate_freq", "2", "value"), ovr("opcache.enable", "on", "flag"), ovr("opcache.jit", "tracing", "value")},
			[]models.PHPPoolIniOverride{ovr("upload_max_filesize", "64M", "value"), ovr("opcache.jit", "off", "value"), ovr("opcache.enable", "on", "flag"), ovr("opcache.revalidate_freq", "2", "value")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, phppoolops.EffectiveIniOverrides(tc.admin, tc.tenant))
		})
	}
}

type fakeTenantOpcache struct{ rows []models.PHPPoolTenantOpcache }

func (f *fakeTenantOpcache) ListByPool(context.Context, string) ([]models.PHPPoolTenantOpcache, error) {
	return f.rows, nil
}
func (f *fakeTenantOpcache) Upsert(context.Context, string, string, string, string) error { return nil }
func (f *fakeTenantOpcache) Delete(context.Context, string, string) error                 { return nil }

func layeredDeps(ag *seqAgent, domains []models.Domain) phppoolops.ReconcileDeps {
	deps := dedDeps(ag, domains)
	deps.Overrides = phppoolops.NewLayeredOverrides(
		&fakeOverrides{list: []models.PHPPoolIniOverride{ovr("opcache.memory_consumption", "999", "value"), ovr("opcache.max_accelerated_files", "100000", "value")}},
		&fakeTenantOpcache{rows: []models.PHPPoolTenantOpcache{
			{ID: "t1", PoolID: "P1", Directive: "opcache.memory_consumption", Value: "600", Kind: "value"},
			{ID: "t2", PoolID: "P1", Directive: "opcache.enable", Value: "on", Kind: "flag"},
		}})
	return deps
}

func applied(t *testing.T, params map[string]any) (values map[string]string, flags map[string]string) {
	t.Helper()
	values, flags = map[string]string{}, map[string]string{}
	for _, kv := range params["admin_values"].([]map[string]string) {
		values[kv["name"]] = kv["value"]
	}
	for _, kv := range params["admin_flags"].([]map[string]string) {
		flags[kv["name"]] = kv["value"]
	}
	return values, flags
}

// The pool apply carries the merged set.
func TestReconcileViaAgent_CarriesMergedOverrides(t *testing.T) {
	ag := &seqAgent{}
	require.NoError(t, phppoolops.ReconcileViaAgent(layeredDeps(ag, nil), dedPool()))
	require.Equal(t, []string{"php.pool.apply"}, ag.cmds)
	values, flags := applied(t, ag.params[0])
	assert.Equal(t, "600", values["opcache.memory_consumption"], "the tenant's lower value")
	assert.Equal(t, "100000", values["opcache.max_accelerated_files"], "the admin's value, untouched")
	assert.Equal(t, "on", flags["opcache.enable"])
}

// A dedicated per-site master copies the base params, so the startup-ini
// directives reach it too (GH #2680).
func TestApplyDedicated_CarriesMergedOverrides(t *testing.T) {
	ag := &seqAgent{}
	dom := dedDomain(dedDomainA, "a.example.com", true)
	_, err := phppoolops.ApplyDedicated(context.Background(), layeredDeps(ag, []models.Domain{dom}), dedPool(), dom, 50, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"php.pool.cpu", "php.pool.apply"}, ag.cmds)
	apply := ag.params[1]
	assert.Equal(t, "alice-s01arz3ndektsv4rrffq69g5fav", apply["slug"])
	values, flags := applied(t, apply)
	assert.Equal(t, "600", values["opcache.memory_consumption"])
	assert.Equal(t, "100000", values["opcache.max_accelerated_files"])
	assert.Equal(t, "on", flags["opcache.enable"])
	_, err = json.Marshal(apply)
	require.NoError(t, err)
}

// A repository that is not layered has only the administrator's layer.
func TestListEffective_PlainRepositoryIsAdminLayer(t *testing.T) {
	rows, err := phppoolops.ListEffective(context.Background(), &fakeOverrides{list: []models.PHPPoolIniOverride{ovr("opcache.jit", "off", "value")}}, "P1")
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}
