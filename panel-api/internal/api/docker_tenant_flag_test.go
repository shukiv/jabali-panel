package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
)

func TestTenantDockerFlagPath(t *testing.T) {
	if got := tenantDockerFlagPath(""); got != "/etc/jabali/docker-tenant-enabled" {
		t.Fatalf("tenantDockerFlagPath(\"\") = %q, want /etc/jabali/docker-tenant-enabled", got)
	}
	if got := tenantDockerFlagPath("/x/y"); got != "/x/y" {
		t.Fatalf("tenantDockerFlagPath(\"/x/y\") = %q, want /x/y", got)
	}
}

func TestRequireTenantDockerEnabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	claims := &auth.AccessClaims{UserID: "u1"}

	t.Run("absent flag answers 403", func(t *testing.T) {
		h := &userDockerAppHandler{cfg: UserDockerAppHandlerConfig{TenantFlagPath: filepath.Join(t.TempDir(), "absent")}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ginctx.SetClaims(c, claims)
		h.requireTenantDockerEnabled(c)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		if got := rec.Body.String(); got == "" || !strings.Contains(got, "docker_tenant_not_enabled") {
			t.Fatalf("body = %q, want docker_tenant_not_enabled", got)
		}
	})

	t.Run("existing flag does not answer that error", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "enabled")
		if err := os.WriteFile(p, []byte("on"), 0o644); err != nil {
			t.Fatal(err)
		}
		h := &userDockerAppHandler{cfg: UserDockerAppHandlerConfig{TenantFlagPath: p}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ginctx.SetClaims(c, claims)
		h.requireTenantDockerEnabled(c)
		if strings.Contains(rec.Body.String(), "docker_tenant_not_enabled") {
			t.Fatalf("existing flag answered docker_tenant_not_enabled: %d %s", rec.Code, rec.Body.String())
		}
	})
}
