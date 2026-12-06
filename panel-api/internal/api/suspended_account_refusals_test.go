package api

// A suspended account's cron jobs and apps stay stopped: Run now, and start,
// restart and rebuild on an app, are refused with a 409 the caller can tell
// apart, and never reach the agent. Stop stays allowed.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestCronRunNow_SuspendedAccountIs409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
		c.Next()
	})
	alice := "alice"
	jobs := &statusRecordingCronJobs{stubCronJobsForAdmin: &stubCronJobsForAdmin{rows: []*models.CronJob{{
		ID: "01JRVNNMW0000000000000TEST", UserID: "u1", Enabled: true,
		Command: "php /home/alice/example.com/public_html/import.php",
	}}}}
	ag := &runNowAgent{answer: `{"exit_code":0}`}
	RegisterCronRoutes(v1, CronHandlerConfig{
		CronJobs: jobs,
		Users:    cronEditUsers{byID: map[string]*models.User{"u1": {ID: "u1", Username: &alice, Suspended: true}}},
		Domains:  cronEditDomains{byUser: map[string][]models.Domain{}},
		Agent:    ag,
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, runNowPath, nil))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"account_suspended"`) {
		t.Fatalf("status %d body %s, want 409 account_suspended", w.Code, w.Body)
	}
	if ag.params != nil {
		t.Fatalf("the agent must not be asked to run the job: %v", ag.params)
	}
}

type suspendedOwnerUsers struct {
	repository.UserRepository
	u *models.User
}

func (s suspendedOwnerUsers) FindByID(context.Context, string) (*models.User, error) { return s.u, nil }

func TestPythonAppControl_SuspendedAccountRefusesStartButAllowsStop(t *testing.T) {
	gin.SetMode(gin.TestMode)
	port := 20017
	for action, want := range map[string]int{"start": http.StatusConflict, "restart": http.StatusConflict, "rebuild": http.StatusConflict, "stop": http.StatusOK} {
		ag := &pyControlFakeAgent{}
		h := &pythonAppHandler{cfg: PythonAppHandlerConfig{
			Apps:  &pyDeleteFakeApps{app: &models.PythonApp{ID: "app1", UserID: "u1", DomainID: "dom1", LoopbackPort: &port}, order: &pyDeleteOrder{}},
			Users: suspendedOwnerUsers{u: &models.User{ID: "u1", Suspended: true}},
			Agent: ag,
		}}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		body, _ := json.Marshal(map[string]string{"action": action})
		c.Request = httptest.NewRequest("POST", "/python-apps/app1/control", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: "app1"}}
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
		h.control(c)
		if w.Code != want {
			t.Errorf("%s: status %d body %s, want %d", action, w.Code, w.Body, want)
		}
		if want == http.StatusConflict && (len(ag.calls) != 0 || !strings.Contains(w.Body.String(), `"account_suspended"`)) {
			t.Errorf("%s: body %s, agent calls %v; want account_suspended and no agent call", action, w.Body, ag.calls)
		}
	}
}
