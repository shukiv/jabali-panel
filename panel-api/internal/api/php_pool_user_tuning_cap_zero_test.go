package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// A package row that still holds fpm_max_children_cap = 0 (new writes of 0 are
// refused) is read as the default cap 20, never as "no package cap": the tenant
// would otherwise tune pm.max_children up to the global 100.

// presetModesRepo serves one performance mode that asks for 64 workers.
type presetModesRepo struct{ mockModesRepo }

func (presetModesRepo) Get(context.Context, string) (*models.PHPPerformanceMode, error) {
	return &models.PHPPerformanceMode{PmMode: "ondemand", PmMaxChildren: 64, ProcessIdleTimeoutSeconds: 60}, nil
}

func capZeroTuningRouter(t *testing.T, packageCap uint32) (*gin.Engine, *mockPHPPoolRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
		c.Next()
	})
	pkgID := "pkg1"
	pr := newMockPHPPoolRepo()
	if err := pr.Create(context.Background(), &models.PHPPool{ID: "p84", UserID: "u1", PHPVersion: "8.4"}); err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	RegisterPHPUserTuningRoutes(r.Group("/api/v1"), PHPUserTuningHandlerConfig{
		Agent: &mockAgent{},
		Users: &mockUserRepo{users: map[string]*models.User{"u1": {ID: "u1", PackageID: &pkgID}}},
		Packages: &mockPackageRepo{packages: map[string]*models.HostingPackage{
			"pkg1": {ID: "pkg1", FpmUserCanEdit: true, FpmAdvancedMode: true, FpmMaxChildrenCap: packageCap},
		}},
		PHPPools:            pr,
		PHPPoolIniOverrides: mockPHPPoolIniOverrideRepo{},
		Modes:               presetModesRepo{},
	})
	return r, pr
}

// capZeroPut sends a tuning PUT and returns the pm_max_children the pool got.
func capZeroPut(t *testing.T, r *gin.Engine, pr *mockPHPPoolRepo, path, body string) uint32 {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT %s: want 200, got %d: %s", path, w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			PmMaxChildren uint32 `json:"pm_max_children"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	pr.settleReconcile(t)
	return resp.Data.PmMaxChildren
}

func TestUserTuning_PackageCapZeroIsReadAsTheDefaultCap(t *testing.T) {
	t.Run("custom tuning 64 is held to 20", func(t *testing.T) {
		r, pr := capZeroTuningRouter(t, 0)
		got := capZeroPut(t, r, pr, "/api/v1/me/php-pool-tuning", `{"php_version":"8.4","pm_mode":"ondemand","pm_max_children":64}`)
		if got != 20 {
			t.Fatalf("pm_max_children = %d, want 20 (a stored cap of 0 is the default cap)", got)
		}
	})
	t.Run("a preset of 64 is held to 20", func(t *testing.T) {
		r, pr := capZeroTuningRouter(t, 0)
		got := capZeroPut(t, r, pr, "/api/v1/me/php-performance-mode", `{"php_version":"8.4","mode":"big"}`)
		if got != 20 {
			t.Fatalf("pm_max_children = %d, want 20 (a stored cap of 0 is the default cap)", got)
		}
	})
	t.Run("a real cap still applies as stored", func(t *testing.T) {
		r, pr := capZeroTuningRouter(t, 80)
		got := capZeroPut(t, r, pr, "/api/v1/me/php-pool-tuning", `{"php_version":"8.4","pm_mode":"ondemand","pm_max_children":64}`)
		if got != 64 {
			t.Fatalf("pm_max_children = %d, want 64 (under the package's 80)", got)
		}
	})
	for _, path := range []string{"/api/v1/me/php-fpm-policy", "/api/v1/me/php-pool-tuning"} {
		t.Run("GET "+path+" shows 20", func(t *testing.T) {
			r, _ := capZeroTuningRouter(t, 0)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			var body struct {
				MaxChildrenCap uint32 `json:"max_children_cap"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
				t.Fatalf("status %d decode %v: %s", w.Code, err, w.Body.String())
			}
			if body.MaxChildrenCap != 20 {
				t.Fatalf("max_children_cap = %d, want 20", body.MaxChildrenCap)
			}
		})
	}
}
