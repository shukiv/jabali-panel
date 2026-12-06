package api

// The create handler names a tenant's database user <linux user>_<name> and an
// admin's with the bare name, and refuses a tenant that has no linux user. The
// admin side is what authz.CanManageServer decides (reseller slice 0).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// nameDBUsers records the name the handler checks and reports it taken, so
// the create stops at 409 before any agent call.
type nameDBUsers struct {
	quotaDBUsers
	checked string
}

func (f *nameDBUsers) ExistsByUserAndUsername(_ context.Context, _ string, name string) (bool, error) {
	f.checked = name
	return true, nil
}

func TestDatabaseUser_Create_NameDependsOnServerAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name        string
		admin       bool
		linuxUser   string
		wantCode    int
		wantChecked string
	}{
		{"tenant gets the prefix", false, "tenant", http.StatusConflict, "tenant_app_user"},
		{"admin gets the bare name", true, "tenant", http.StatusConflict, "app_user"},
		{"tenant without a linux user is refused", false, "", http.StatusInternalServerError, ""},
		{"admin without a linux user is not", true, "", http.StatusConflict, "app_user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := quotaHandler(0, 0)
			var uname *string
			if tc.linuxUser != "" {
				uname = &tc.linuxUser
			}
			h.cfg.Users = &quotaUsers{u: &models.User{ID: "u1", Username: uname}}
			dbu := &nameDBUsers{}
			h.cfg.DatabaseUsers = dbu

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/database-users", strings.NewReader(`{"username":"app_user"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1", IsAdmin: tc.admin})
			h.create(c)

			if w.Code != tc.wantCode || dbu.checked != tc.wantChecked {
				t.Fatalf("got %d checking %q, want %d checking %q: %s", w.Code, dbu.checked, tc.wantCode, tc.wantChecked, w.Body.String())
			}
		})
	}
}
