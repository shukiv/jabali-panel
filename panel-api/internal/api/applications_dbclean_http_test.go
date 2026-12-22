package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/apps"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	cleanPlanID    = "01JZ0000000000000000000001"
	cleanRunID     = "01JZ0000000000000000000002"
	cleanApplyBody = `{"plan_id":"` + cleanPlanID + `","hosts":["evil.example"]}`
	cleanUndoBody  = `{"run_id":"` + cleanRunID + `"}`
)

type cleanAudit []*models.AuditEvent

func (a *cleanAudit) Record(e *models.AuditEvent) { *a = append(*a, e) }

func cleanRouter(t *testing.T, claims auth.AccessClaims, ag *agent.MockClient) (*gin.Engine, *cleanAudit) {
	t.Helper()
	installs, domains, users := wpUserAndDomain()
	for _, inst := range []models.ApplicationInstall{
		{ID: integrityInstallID, UserID: "user1", DomainID: "domain1", AppType: "wordpress", DBID: models.DBIDPtr("db1")},
		{ID: "other", UserID: "user2", AppType: "wordpress"},
		{ID: "nonwp", UserID: "user1", AppType: "drupal"},
	} {
		require.NoError(t, installs.Create(context.Background(), &inst))
	}
	certs := &MockSSLCertificateRepository{}
	certs.On("FindByDomainID", mock.Anything, "domain1").Return(nil, repository.ErrNotFound)
	log := &cleanAudit{}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1", func(c *gin.Context) { ginctx.SetClaims(c, &claims) }, middleware.AuditRecord(log))
	RegisterApplicationRoutes(v1, ApplicationHandlerConfig{
		ApplicationInstalls: installs, Domains: domains, Users: users, SSLCerts: certs, Apps: apps.New(), Agent: ag,
		Databases: &mockDatabaseRepo{databases: []models.Database{{ID: "db1", UserID: "user1", Engine: "mariadb", Name: "site"}}},
	})
	return r, log
}

func TestDBCleanGateBeforeLookup(t *testing.T) {
	for _, tc := range []struct {
		claims auth.AccessClaims
		id     string
		status int
		code   string
	}{
		{auth.AccessClaims{UserID: "user1"}, integrityInstallID, 403, "db_clean_admin_only"},
		{auth.AccessClaims{UserID: "user1"}, "other", 403, "db_clean_admin_only"},
		{auth.AccessClaims{UserID: "user1"}, "missing", 403, "db_clean_admin_only"},
		{auth.AccessClaims{UserID: "user1", ImpersonatedBy: "reseller"}, integrityInstallID, 403, "db_clean_admin_only"},
		{auth.AccessClaims{UserID: "user1", ImpersonatedBy: "admin", ImpersonatorIsAdmin: true}, "other", 404, "install_not_found"},
		{auth.AccessClaims{UserID: "admin", IsAdmin: true}, "nonwp", 400, "db_clean_only_for_wordpress"},
		{auth.AccessClaims{UserID: "admin", IsAdmin: true}, "missing", 404, "install_not_found"},
	} {
		ag := agent.NewMockClient()
		r, _ := cleanRouter(t, tc.claims, ag)
		for _, action := range []string{"plan", "apply", "undo"} {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/applications/"+tc.id+"/db-clean/"+action, nil))
			require.Equal(t, tc.status, w.Code, action+" "+tc.id)
			require.JSONEq(t, `{"error":"`+tc.code+`"}`, w.Body.String())
		}
		require.Empty(t, ag.Calls())
	}
}

func TestDBCleanHTTPAndAudit(t *testing.T) {
	for _, claims := range []auth.AccessClaims{{UserID: "admin", IsAdmin: true}, {UserID: "user1", ImpersonatedBy: "admin", ImpersonatorIsAdmin: true}} {
		item := "post:5@evil.example"
		ag := agent.NewMockClient().
			On(agentwire.WPDBCleanPlanCmd, agentwire.WPDBCleanPlan{PlanID: cleanPlanID, Items: []agentwire.WPDBCleanItem{
				{ID: item, Action: "fix", OldExcerpt: "<script>"}, {ID: "post:6", Action: "manual", Reason: "private reason"},
			}}).
			On(agentwire.WPDBCleanApplyCmd, agentwire.WPDBCleanApplyResult{RunID: cleanRunID, Applied: []string{item}, Skipped: []string{"post:7"}, SkipReasons: map[string]string{"post:7": "private reason"}, ObjectCacheDropIn: true}).
			On(agentwire.WPDBCleanUndoCmd, agentwire.WPDBCleanUndoResult{Restored: []string{item}}).
			On("nginx.cache.purge", gin.H{})
		r, log := cleanRouter(t, claims, ag)
		for i, op := range []struct{ action, body, count string }{{"plan", "{}", "fix_count"}, {"apply", cleanApplyBody, "applied_count"}, {"undo", cleanUndoBody, "restored_count"}} {
			status, out := repairRequest(t, r, "POST", "/db-clean/"+op.action, op.body)
			require.Equal(t, 200, status, out)
			switch op.action {
			case "plan":
				require.Equal(t, cleanPlanID, out["plan_id"])
				require.Equal(t, "<script>", out["items"].([]any)[0].(map[string]any)["old_excerpt"])
			case "apply":
				require.Equal(t, cleanRunID, out["result"].(map[string]any)["run_id"])
				require.Contains(t, out["cache_steps"], map[string]any{"step": "object_cache", "ok": false, "detail": WPDBCleanFlushManually})
			case "undo":
				require.Contains(t, out["cache_steps"], map[string]any{"step": "page_cache", "ok": true, "detail": "purged for example.com"})
			}
			require.Len(t, *log, i+1)
			e := (*log)[i]
			require.Equal(t, "admin", *e.ActorUserID)
			require.Equal(t, models.AuditActorAdmin, e.ActorKind)
			require.Equal(t, models.AuditResultOK, e.Result)
			require.Equal(t, "app.injection_cleanup."+op.action, e.Action)
			require.Equal(t, "app_install", e.TargetType)
			require.Equal(t, integrityInstallID, e.TargetID)
			var meta map[string]any
			require.NoError(t, json.Unmarshal(e.Meta, &meta))
			require.Equal(t, 1.0, meta[op.count])
			require.Contains(t, string(e.Meta), item)
			require.NotContains(t, string(e.Meta), "script")
			require.NotContains(t, string(e.Meta), "private")
			if op.action != "undo" {
				require.Equal(t, cleanPlanID, meta["plan_id"])
			}
			if op.action != "plan" {
				require.Equal(t, cleanRunID, meta["run_id"])
			}
		}
	}
}

func TestDBCleanRequestValidation(t *testing.T) {
	ag := agent.NewMockClient()
	r, _ := cleanRouter(t, auth.AccessClaims{UserID: "admin", IsAdmin: true}, ag)
	const start = `{"plan_id":"` + cleanPlanID + `",`
	for _, body := range []string{
		`{"plan_id":"` + cleanPlanID + `"}`,
		start + `"items":["a"],"hosts":["b"]}`,
		start + `"hosts":["b"],"all_fixes":true}`,
		`{"plan_id":"invalid","all_fixes":true}`,
		start + `"items":["post:\u0000"]}`,
		start + `"hosts":["a\u007fb"]}`,
		start + `"hosts":["` + "\xff" + `"]}`,
		start + `"items":["` + strings.Repeat("א", 151) + `"]}`,
		start + `"hosts":[` + strings.Repeat(`"a",`, 200) + `"b"]}`,
	} {
		status, out := repairRequest(t, r, "POST", "/db-clean/apply", body)
		require.Equal(t, 400, status, body)
		require.Equal(t, "invalid_request", out["error"])
	}
	status, out := repairRequest(t, r, "POST", "/db-clean/undo", `{"run_id":"invalid"}`)
	require.Equal(t, 400, status)
	require.Equal(t, "invalid_request", out["error"])
	require.Empty(t, ag.Calls())
}

func TestDBCleanAgentErrors(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{agentwire.CodeInvalidArgument, "db_clean_refused"},
		{agentwire.CodeNotFound, "db_clean_refused"},
		{agentwire.CodeFailedPrecondition, "db_clean_refused"},
		{agentwire.CodeInternal, "db_clean_failed"},
		{agentwire.CodeDeadlineExceeded, "db_clean_timeout"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			message := "The old values are kept as run " + cleanRunID + "."
			ag := agent.NewMockClient().OnError(agentwire.WPDBCleanApplyCmd, &agentwire.AgentError{Code: tc.code, Message: message})
			r, log := cleanRouter(t, auth.AccessClaims{IsAdmin: true, UserID: "admin"}, ag)
			status, out := repairRequest(t, r, "POST", "/db-clean/apply", cleanApplyBody)
			require.Equal(t, 422, status)
			require.Equal(t, tc.want, out["error"])
			if tc.want == "db_clean_timeout" {
				require.NotContains(t, out, "detail")
			} else {
				require.Equal(t, message, out["detail"])
			}
			require.Len(t, *log, 1)
			e := (*log)[0]
			require.Equal(t, models.AuditResultError, e.Result)
			require.JSONEq(t, `{"plan_id":"`+cleanPlanID+`","error":"`+tc.code+`"}`, string(e.Meta))
		})
	}
}

func TestDBCleanNoChangesSkipCaches(t *testing.T) {
	ag := agent.NewMockClient().
		On(agentwire.WPDBCleanApplyCmd, agentwire.WPDBCleanApplyResult{ObjectCacheDropIn: true}).
		On(agentwire.WPDBCleanUndoCmd, agentwire.WPDBCleanUndoResult{ObjectCacheDropIn: true})
	r, _ := cleanRouter(t, auth.AccessClaims{IsAdmin: true, UserID: "admin"}, ag)
	for _, op := range []struct{ action, body string }{
		{"apply", `{"plan_id":"` + cleanPlanID + `","items":["post:5"]}`},
		{"apply", `{"plan_id":"` + cleanPlanID + `","all_fixes":true}`},
		{"undo", cleanUndoBody},
	} {
		status, out := repairRequest(t, r, "POST", "/db-clean/"+op.action, op.body)
		require.Equal(t, 200, status, out)
		require.Equal(t, []any{}, out["cache_steps"])
	}
	require.Len(t, ag.Calls(), 3)
}
