package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// statefulTenantOpcacheRepo is an in-memory php_pool_tenant_opcache.
type statefulTenantOpcacheRepo struct {
	mu   sync.Mutex
	rows map[string]models.PHPPoolTenantOpcache // poolID|directive
}

func newStatefulTenantOpcacheRepo() *statefulTenantOpcacheRepo {
	return &statefulTenantOpcacheRepo{rows: map[string]models.PHPPoolTenantOpcache{}}
}

func (r *statefulTenantOpcacheRepo) ListByPool(_ context.Context, poolID string) ([]models.PHPPoolTenantOpcache, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []models.PHPPoolTenantOpcache
	for _, v := range r.rows {
		if v.PoolID == poolID {
			out = append(out, v)
		}
	}
	return out, nil
}

func (r *statefulTenantOpcacheRepo) Upsert(_ context.Context, poolID, directive, value, kind string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows[poolID+"|"+directive] = models.PHPPoolTenantOpcache{ID: "t-" + directive, PoolID: poolID, Directive: directive, Value: value, Kind: kind, CreatedAt: time.Unix(0, 0)}
	return nil
}

func (r *statefulTenantOpcacheRepo) Delete(_ context.Context, poolID, directive string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.rows, poolID+"|"+directive)
	return nil
}

func (r *statefulTenantOpcacheRepo) row(poolID, dir string) (models.PHPPoolIniOverride, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.rows[poolID+"|"+dir]
	return v.AsIniOverride(), ok
}

func addAdminRow(t *testing.T, ov *statefulOverrideRepo, dir, value, kind string) {
	t.Helper()
	if err := ov.Create(context.Background(), &models.PHPPoolIniOverride{ID: "a-" + dir, PoolID: "p1", Directive: dir, Value: value, Kind: kind}); err != nil {
		t.Fatal(err)
	}
}

func getOpcacheJSON(t *testing.T, r http.Handler) opcacheSettings {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/me/php-opcache?php_version=8.4", nil))
	var got opcacheSettings
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %d %s: %v", w.Code, w.Body.String(), err)
	}
	return got
}

// GH #2964 reporter's case: the administrator's memory and file count survive a
// tenant save that sends neither, and still apply.
func TestOpcacheLayers_TenantSaveKeepsAdminValues(t *testing.T) {
	ov := newStatefulOverrideRepo()
	addAdminRow(t, ov, dirOpcacheMemory, "999", "value")
	addAdminRow(t, ov, dirOpcacheMaxFiles, "100000", "value")
	var applied map[string]any
	r := setupOpcacheRouterLayers(t, ov, ov.tenant, nil, func(cmd string, params any) {
		if cmd == "php.pool.apply" {
			applied, _ = params.(map[string]any)
		}
	})

	if w := putOpcache(t, r, `{"php_version":"8.4","enable":true}`); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	for dir, want := range map[string]string{dirOpcacheMemory: "999", dirOpcacheMaxFiles: "100000"} {
		if o, ok := ov.byDirective("p1", dir); !ok || o.Value != want {
			t.Errorf("admin %s = %+v ok=%v, want %s kept", dir, o, ok, want)
		}
	}
	got := getOpcacheJSON(t, r)
	if got.MemoryConsumptionMB == nil || *got.MemoryConsumptionMB != 999 || got.MaxAcceleratedFiles == nil || *got.MaxAcceleratedFiles != 100000 {
		t.Fatalf("effective = %v / %v, want 999 / 100000", got.MemoryConsumptionMB, got.MaxAcceleratedFiles)
	}
	if got.Admin == nil || got.Admin.MemoryConsumptionMB == nil || *got.Admin.MemoryConsumptionMB != 999 || got.Admin.Enable != nil {
		t.Fatalf("admin view = %+v", got.Admin)
	}
	if got.Tenant == nil || got.Tenant.Enable == nil || !*got.Tenant.Enable || got.Tenant.MemoryConsumptionMB != nil {
		t.Fatalf("tenant view = %+v", got.Tenant)
	}
	body, _ := json.Marshal(applied)
	for _, want := range []string{`"opcache.memory_consumption"`, `"999"`, `"opcache.max_accelerated_files"`, `"100000"`, `"opcache.enable"`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("pool apply params lack %s: %s", want, body)
		}
	}
}

func TestOpcacheLayers_SizeCeiling(t *testing.T) {
	t.Run("lower than the admin value is saved", func(t *testing.T) {
		ov := newStatefulOverrideRepo()
		addAdminRow(t, ov, dirOpcacheMemory, "999", "value")
		r := setupOpcacheRouter(t, ov, nil)
		if w := putOpcache(t, r, `{"php_version":"8.4","memory_consumption_mb":600}`); w.Code != http.StatusOK {
			t.Fatalf("want 200, got %d %s", w.Code, w.Body.String())
		}
		if o, ok := ov.tenantRow("p1", dirOpcacheMemory); !ok || o.Value != "600" {
			t.Errorf("tenant layer = %+v ok=%v, want 600", o, ok)
		}
		if got := getOpcacheJSON(t, r); got.MemoryConsumptionMB == nil || *got.MemoryConsumptionMB != 600 {
			t.Errorf("effective = %v, want 600", got.MemoryConsumptionMB)
		}
	})
	t.Run("above the admin value is refused", func(t *testing.T) {
		ov := newStatefulOverrideRepo()
		addAdminRow(t, ov, dirOpcacheMemory, "999", "value")
		var calls []string
		r := setupOpcacheRouterLayers(t, ov, ov.tenant, &calls, nil)
		w := putOpcache(t, r, `{"php_version":"8.4","memory_consumption_mb":1000}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"above_admin_limit"`) || !strings.Contains(w.Body.String(), "999") {
			t.Fatalf("want 400 above_admin_limit naming 999, got %d %s", w.Code, w.Body.String())
		}
		if len(ov.tenant.rows) != 0 || len(calls) != 0 {
			t.Errorf("a refused save wrote %v / called %v", ov.tenant.rows, calls)
		}
	})
	t.Run("files and JIT buffer follow the same ceiling", func(t *testing.T) {
		ov := newStatefulOverrideRepo()
		addAdminRow(t, ov, dirOpcacheMaxFiles, "20000", "value")
		addAdminRow(t, ov, dirOpcacheJitBufferSize, "64M", "value")
		r := setupOpcacheRouter(t, ov, nil)
		for _, body := range []string{`{"php_version":"8.4","max_accelerated_files":20001}`, `{"php_version":"8.4","jit_buffer_size_mb":65}`} {
			if w := putOpcache(t, r, body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"above_admin_limit"`) {
				t.Errorf("%s: want above_admin_limit, got %d %s", body, w.Code, w.Body.String())
			}
		}
		if w := putOpcache(t, r, `{"php_version":"8.4","max_accelerated_files":20000,"jit_buffer_size_mb":64}`); w.Code != http.StatusOK {
			t.Errorf("at the ceiling: want 200, got %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("an admin value above 512 raises the tenant's maximum", func(t *testing.T) {
		ov := newStatefulOverrideRepo()
		addAdminRow(t, ov, dirOpcacheMemory, "999", "value")
		r := setupOpcacheRouter(t, ov, nil)
		if w := putOpcache(t, r, `{"php_version":"8.4","memory_consumption_mb":900}`); w.Code != http.StatusOK {
			t.Fatalf("want 200, got %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("no admin value keeps the flat cap", func(t *testing.T) {
		r := setupOpcacheRouter(t, newStatefulOverrideRepo(), nil)
		if w := putOpcache(t, r, `{"php_version":"8.4","memory_consumption_mb":600}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_memory"`) {
			t.Fatalf("want 400 invalid_memory, got %d %s", w.Code, w.Body.String())
		}
	})
}

func TestOpcacheLayers_SetByAdmin(t *testing.T) {
	for _, tc := range []struct{ dir, value, kind, body string }{
		{dirOpcacheEnable, "on", "flag", `{"php_version":"8.4","enable":false}`},
		{dirOpcacheValidateTS, "off", "flag", `{"php_version":"8.4","validate_timestamps":true}`},
		{dirOpcacheRevalFreq, "60", "value", `{"php_version":"8.4","revalidate_freq":10}`},
		{dirOpcacheJit, "tracing", "value", `{"php_version":"8.4","jit_enabled":false}`},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			ov := newStatefulOverrideRepo()
			addAdminRow(t, ov, tc.dir, tc.value, tc.kind)
			r := setupOpcacheRouter(t, ov, nil)
			w := putOpcache(t, r, tc.body)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"set_by_admin"`) {
				t.Fatalf("want 400 set_by_admin, got %d %s", w.Code, w.Body.String())
			}
			if len(ov.tenant.rows) != 0 {
				t.Errorf("a refused save wrote %v", ov.tenant.rows)
			}
			// The same field with no admin value saves.
			free := newStatefulOverrideRepo()
			if w := putOpcache(t, setupOpcacheRouter(t, free, nil), tc.body); w.Code != http.StatusOK {
				t.Errorf("without an admin value: want 200, got %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// A field left out of the save drops the tenant's own row and nothing else.
func TestOpcacheLayers_OmittedFieldDeletesOnlyTenantRow(t *testing.T) {
	ov := newStatefulOverrideRepo()
	addAdminRow(t, ov, dirOpcacheMemory, "999", "value")
	r := setupOpcacheRouter(t, ov, nil)
	if w := putOpcache(t, r, `{"php_version":"8.4","memory_consumption_mb":600,"enable":true}`); w.Code != http.StatusOK {
		t.Fatalf("set: %d %s", w.Code, w.Body.String())
	}
	if w := putOpcache(t, r, `{"php_version":"8.4","enable":true}`); w.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", w.Code, w.Body.String())
	}
	if _, ok := ov.tenantRow("p1", dirOpcacheMemory); ok {
		t.Error("the tenant's memory row should be gone")
	}
	if _, ok := ov.tenantRow("p1", dirOpcacheEnable); !ok {
		t.Error("the tenant's enable row should stay")
	}
	if o, ok := ov.byDirective("p1", dirOpcacheMemory); !ok || o.Value != "999" {
		t.Errorf("admin memory = %+v ok=%v, want 999", o, ok)
	}
	if got := getOpcacheJSON(t, r); got.MemoryConsumptionMB == nil || *got.MemoryConsumptionMB != 999 {
		t.Errorf("effective memory = %v, want the admin's 999", got.MemoryConsumptionMB)
	}
}

// The admin's override list stays the admin layer; the tenant's OPcache choices
// come alongside it.
func TestOpcacheLayers_AdminListShowsTenantRows(t *testing.T) {
	_, ov, pools := setupIniOverrideRouter(t)
	tn := newStatefulTenantOpcacheRepo()
	_ = tn.Upsert(context.Background(), "p1", dirOpcacheMemory, "600", "value")
	gin.SetMode(gin.TestMode)
	r2 := gin.New()
	r2.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin1", IsAdmin: true})
		c.Next()
	})
	RegisterPHPPoolRoutes(r2.Group("/api/v1"), PHPPoolHandlerConfig{PHPPools: pools, PHPPoolIniOverrides: ov, PHPPoolTenantOpcache: tn})
	w := iniOverrideReq(t, r2, http.MethodGet, "/api/v1/php-pools/p1/ini-overrides", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var got struct {
		Data          []models.PHPPoolIniOverride   `json:"data"`
		TenantOpcache []models.PHPPoolTenantOpcache `json:"tenant_opcache"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Data) != 2 || len(got.TenantOpcache) != 1 || got.TenantOpcache[0].Value != "600" {
		t.Fatalf("data %d rows, tenant_opcache %+v", len(got.Data), got.TenantOpcache)
	}
}
