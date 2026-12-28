package backupmetadata

import (
	"context"
	"encoding/json"
	"testing"

	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2964: the tenant's OPcache layer travels with the pool next to the
// administrator's ini overrides.

type tnOpcache struct {
	repository.PHPPoolTenantOpcacheRepository
	rows map[string]map[string]models.PHPPoolTenantOpcache // pool -> directive
}

func newTnOpcache() *tnOpcache {
	return &tnOpcache{rows: map[string]map[string]models.PHPPoolTenantOpcache{}}
}

func (r *tnOpcache) ListByPool(_ context.Context, poolID string) ([]models.PHPPoolTenantOpcache, error) {
	var out []models.PHPPoolTenantOpcache
	for _, v := range r.rows[poolID] {
		out = append(out, v)
	}
	return out, nil
}

func (r *tnOpcache) Upsert(_ context.Context, poolID, directive, value, kind string) error {
	if r.rows[poolID] == nil {
		r.rows[poolID] = map[string]models.PHPPoolTenantOpcache{}
	}
	r.rows[poolID][directive] = models.PHPPoolTenantOpcache{ID: "t-" + directive, PoolID: poolID, Directive: directive, Value: value, Kind: kind}
	return nil
}

func TestBackup_TenantOpcacheRoundTrip(t *testing.T) {
	user := &models.User{ID: "u-alice", Email: "alice@example.com"}
	pools := &bpPools{rows: []models.PHPPool{{ID: "p1", UserID: "u-alice", PHPVersion: "8.4", PmMode: "ondemand", PmMaxChildren: 5}}}
	admin := &bpIni{byPool: map[string][]models.PHPPoolIniOverride{
		"p1": {{ID: "a1", PoolID: "p1", Directive: "opcache.memory_consumption", Value: "999", Kind: "value"}},
	}}
	tenant := newTnOpcache()
	_ = tenant.Upsert(context.Background(), "p1", "opcache.memory_consumption", "600", "value")
	_ = tenant.Upsert(context.Background(), "p1", "opcache.enable", "on", "flag")

	m := Build(context.Background(), user, Deps{PHPPools: pools, PHPPoolIni: admin, PHPPoolTenantOpcache: tenant})
	if len(m.PHPPools) != 1 || len(m.PHPPools[0].IniOverrides) != 1 || len(m.PHPPools[0].TenantOpcache) != 2 {
		t.Fatalf("pool = %+v, want 1 admin row and 2 tenant rows", m.PHPPools)
	}

	// Through the bundle's JSON, into an empty pool.
	raw, err := json.Marshal(m.PHPPools[0])
	if err != nil {
		t.Fatal(err)
	}
	var back internalbackup.MetadataPHPPool
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	dst := newTnOpcache()
	var r ApplyResult
	if !restorePoolTenantOpcache(context.Background(), Deps{PHPPoolTenantOpcache: dst}, &r, "p9", back.TenantOpcache) {
		t.Fatalf("nothing restored: %+v", r)
	}
	if got := dst.rows["p9"]["opcache.memory_consumption"]; got.Value != "600" || got.Kind != "value" {
		t.Errorf("memory = %+v, want 600", got)
	}
	if got := dst.rows["p9"]["opcache.enable"]; got.Value != "on" || got.Kind != "flag" {
		t.Errorf("enable = %+v, want the flag on", got)
	}
	if len(r.Errors) != 0 {
		t.Errorf("errors: %v", r.Errors)
	}
}

// A backup made before the layer existed has no field: it restores as before.
func TestBackup_OldBundleWithoutTenantOpcache(t *testing.T) {
	var p internalbackup.MetadataPHPPool
	if err := json.Unmarshal([]byte(`{"id":"p1","php_version":"8.4","pm_mode":"ondemand","pm_max_children":5,"status":"active","ini_overrides":[{"id":"a1","directive":"opcache.jit","value":"off","kind":"value"}]}`), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.TenantOpcache) != 0 || len(p.IniOverrides) != 1 {
		t.Fatalf("pool = %+v", p)
	}
	dst := newTnOpcache()
	var r ApplyResult
	if restorePoolTenantOpcache(context.Background(), Deps{PHPPoolTenantOpcache: dst}, &r, "p1", p.TenantOpcache) || len(dst.rows) != 0 || len(r.Errors) != 0 {
		t.Fatalf("an old bundle changed something: %+v %v", dst.rows, r)
	}
}

// Rows an uploaded file adds are held to the form's own directives and checks.
func TestBackup_TenantOpcacheRestoreIsValidated(t *testing.T) {
	dst := newTnOpcache()
	var r ApplyResult
	restorePoolTenantOpcache(context.Background(), Deps{PHPPoolTenantOpcache: dst}, &r, "p1", []internalbackup.MetadataPHPPoolIniOverride{
		{ID: "1", Directive: "memory_limit", Value: "9G", Kind: "value"},                 // not an OPcache form directive
		{ID: "2", Directive: "opcache.file_cache", Value: "on", Kind: "value"},           // admin-only
		{ID: "3", Directive: "opcache.memory_consumption", Value: "x\ny", Kind: "value"}, // bad value
		{ID: "4", Directive: "opcache.revalidate_freq", Value: "5", Kind: "value"},
		{ID: "5", Directive: "opcache.max_accelerated_files", Value: "5", Kind: "value"}, // under the form's minimum
	})
	if len(dst.rows["p1"]) != 1 || dst.rows["p1"]["opcache.revalidate_freq"].Value != "5" {
		t.Fatalf("restored %+v, want only revalidate_freq", dst.rows["p1"])
	}
	if len(r.Errors) != 2 {
		t.Errorf("errors = %v, want the bad value reported", r.Errors)
	}
}
