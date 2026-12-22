package api

// A contained(cron) account's jobs don't run on demand: Run now is a 409
// account_contained and never reaches the agent. A containment that can't be
// read refuses too.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func runNowWithContainment(t *testing.T, stub cronContainmentStub) (*httptest.ResponseRecorder, *runNowAgent) {
	t.Helper()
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
		CronJobs:            jobs,
		Users:               cronEditUsers{byID: map[string]*models.User{"u1": {ID: "u1", Username: &alice}}},
		Domains:             cronEditDomains{byUser: map[string][]models.Domain{}},
		Agent:               ag,
		AccountContainments: stub,
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, runNowPath, nil))
	return w, ag
}

func TestCronRunNow_ContainedCronIs409(t *testing.T) {
	w, ag := runNowWithContainment(t, cronContainmentStub{row: &models.AccountContainment{UserID: "u1", Cron: true}})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"account_contained"`) ||
		!strings.Contains(w.Body.String(), "its cron jobs don't run until the containment is released") {
		t.Fatalf("status %d body %s, want 409 account_contained", w.Code, w.Body)
	}
	if ag.params != nil {
		t.Fatalf("the agent must not be asked to run the job: %v", ag.params)
	}
}

func TestCronRunNow_UnreadableContainmentIsRefused(t *testing.T) {
	w, ag := runNowWithContainment(t, cronContainmentStub{err: errors.New("db down")})
	if w.Code != http.StatusInternalServerError || ag.params != nil {
		t.Fatalf("status %d body %s agent %v, want 500 and no run", w.Code, w.Body, ag.params)
	}
}

func TestCronRunNow_OtherContainmentEffectStillRuns(t *testing.T) {
	w, ag := runNowWithContainment(t, cronContainmentStub{row: &models.AccountContainment{UserID: "u1", Egress: true}})
	if w.Code != http.StatusOK || ag.params == nil {
		t.Fatalf("status %d body %s agent %v, want the job to run", w.Code, w.Body, ag.params)
	}
}

// Both the cron routes' own config and the app installers' carry the
// containment repository into the Cron Job Intake.
func TestCronDeps_CarryTheContainmentRepository(t *testing.T) {
	stub := cronContainmentStub{}
	if d := (&cronHandler{cfg: CronHandlerConfig{AccountContainments: stub}}).cronopsDeps(); d.Containments == nil {
		t.Error("cron handler: cronops.Deps.Containments is nil")
	}
	if d := (ApplicationHandlerConfig{AccountContainments: stub}).cronopsDeps(); d.Containments == nil {
		t.Error("app installers: cronops.Deps.Containments is nil")
	}
}
