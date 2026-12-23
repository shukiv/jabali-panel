package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// A containment READ error refuses (fail safe) but is an internal error: the
// account is not known to be contained, so no door says it is.

func requireInternalNotContained(t *testing.T, what string, code int, body string) {
	t.Helper()
	if code != http.StatusInternalServerError || strings.Contains(body, "account_contained") || !strings.Contains(body, `"internal"`) {
		t.Fatalf("%s: want 500 internal and never account_contained, got %d %s", what, code, body)
	}
}

func TestApplyEnv_ContainmentReadErrorRefusedAsInternal(t *testing.T) {
	h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Containments: &fakeContainments{err: errors.New("db down")}}}
	err := h.applyEnv(context.Background(), &models.DockerApp{ID: "a1", UserID: uname("u1")}, map[string]string{})
	if err == nil || isAccountContained(err) {
		t.Fatalf("want a refusal that is not the containment one, got %v", err)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	respondApplyEnvErr(c, err)
	requireInternalNotContained(t, "env", rec.Code, rec.Body.String())
}

func TestEditDomainPorts_ContainmentReadErrorRefusedAsInternal(t *testing.T) {
	h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Containments: &fakeContainments{err: errors.New("db down")}}}
	err := h.editDomainPorts(context.Background(), &models.DockerApp{ID: "a1", UserID: uname("u1"), Status: models.DockerAppStatusStopped}, nil, nil, "u1", true)
	var de *dockerEditError
	if !errors.As(err, &de) || de.Status != http.StatusInternalServerError || de.Code != "internal" {
		t.Fatalf("want a 500 internal edit error, got %v", err)
	}
}

func TestAutomationDomainActivate_ContainmentReadError(t *testing.T) {
	for name, tc := range map[string]struct {
		repo   containFake
		status int
		code   string
	}{
		"contained":  {containFake{row: &models.AccountContainment{UserID: "u1", SiteOffline: true}}, http.StatusConflict, "account_contained"},
		"read error": {containFake{err: errors.New("db down")}, http.StatusInternalServerError, "internal"},
	} {
		drepo := newMockDomainRepo()
		drepo.domains["d1"] = &models.Domain{ID: "d1", UserID: "u1", Name: "x.com"}
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/automation/domains/d1/unsuspend", nil)
		c.Params = gin.Params{{Key: "id", Value: "d1"}}
		domainSuspendHandler(AutomationConfig{Domains: drepo, AccountContainments: tc.repo}, false)(c)
		body := rec.Body.String()
		if rec.Code != tc.status || !strings.Contains(body, `"`+tc.code+`"`) || (tc.code == "internal" && strings.Contains(body, "account_contained")) {
			t.Errorf("%s: want %d %s, got %d %s", name, tc.status, tc.code, rec.Code, body)
		}
		if drepo.domains["d1"].IsEnabled {
			t.Errorf("%s: the domain must stay disabled", name)
		}
	}
}
