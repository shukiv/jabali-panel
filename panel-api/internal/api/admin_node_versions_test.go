package api

// ADR-0182: the admin's Node.js majors.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type nodeAdminAgent struct {
	errs  map[string]error
	calls []string
	last  map[string]any
}

func (a *nodeAdminAgent) Call(_ context.Context, cmd string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, cmd)
	a.last, _ = params.(map[string]any)
	if err := a.errs[cmd]; err != nil {
		return nil, err
	}
	if cmd == "node.runtime.list" {
		return json.RawMessage(`{"arch":"x64","majors":[{"major":"22","system":true,"installed":true},{"major":"24","installed":true,"version":"24.30.0"},{"major":"26","installed":true,"version":"26.1.0"}],"op_state":"inactive"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

type nodeAdminApps struct {
	repository.PythonAppRepository
	apps []*models.PythonApp
}

func (f *nodeAdminApps) ListAll(context.Context) ([]*models.PythonApp, error) { return f.apps, nil }

func nodeAdminServe(t *testing.T, ag *nodeAdminAgent, isAdmin bool, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1", func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "adm", IsAdmin: isAdmin})
	})
	RegisterAdminNodeVersionRoutes(v1, AdminNodeVersionsConfig{Agent: ag, Apps: &nodeAdminApps{apps: []*models.PythonApp{
		{Name: "shop", Runtime: "node", PythonVersion: "24"},
		{Name: "api", Runtime: "node", PythonVersion: "24"},
		{Name: "blog", Runtime: "node", PythonVersion: "22"},
		{Name: "flask", Runtime: "python", PythonVersion: "24"},
	}}})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/admin/node-versions"+path, bytes.NewBufferString(body)))
	return w
}

func TestAdminNodeVersions_ListCountsTheAppsOnEachMajor(t *testing.T) {
	w := nodeAdminServe(t, &nodeAdminAgent{}, true, "GET", "", "")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got struct {
		Data []struct {
			Major string `json:"major"`
			Apps  int    `json:"apps"`
		} `json:"data"`
		Arch string `json:"arch"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"22": 1, "24": 2, "26": 0} // a Python app's "24" is not Node.js
	if len(got.Data) != 3 || got.Arch != "x64" {
		t.Fatalf("got %+v", got)
	}
	for _, m := range got.Data {
		if m.Apps != want[m.Major] {
			t.Errorf("major %s: %d apps, want %d", m.Major, m.Apps, want[m.Major])
		}
	}
}

func TestAdminNodeVersions_AdminOnly(t *testing.T) {
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "", ""}, {"POST", "", `{"major":"24"}`}, {"POST", "/update", ""}, {"DELETE", "/26", ""},
	} {
		ag := &nodeAdminAgent{}
		if w := nodeAdminServe(t, ag, false, tc.method, tc.path, tc.body); w.Code != 403 || len(ag.calls) != 0 {
			t.Errorf("%s %s as a tenant: %d, agent calls %v", tc.method, tc.path, w.Code, ag.calls)
		}
	}
}

func TestAdminNodeVersions_InstallAndUpdateStartTheUnit(t *testing.T) {
	ag := &nodeAdminAgent{}
	if w := nodeAdminServe(t, ag, true, "POST", "", `{"major":"26"}`); w.Code != 202 {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	if ag.calls[0] != "node.runtime.start_op" || ag.last["action"] != "install" || ag.last["major"] != "26" {
		t.Errorf("install called %v %v", ag.calls, ag.last)
	}
	ag = &nodeAdminAgent{}
	if w := nodeAdminServe(t, ag, true, "POST", "/update", ""); w.Code != 202 || ag.last["action"] != "update" {
		t.Errorf("update: %d %v", w.Code, ag.last)
	}
	for _, major := range []string{"22", "20", "../24", ""} {
		ag = &nodeAdminAgent{}
		w := nodeAdminServe(t, ag, true, "POST", "", `{"major":"`+major+`"}`)
		if w.Code != 400 || len(ag.calls) != 0 {
			t.Errorf("install %q: %d, agent calls %v", major, w.Code, ag.calls)
		}
	}
	busy := &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "a Node.js install or update is already running"}
	ag = &nodeAdminAgent{errs: map[string]error{"node.runtime.start_op": busy}}
	if w := nodeAdminServe(t, ag, true, "POST", "/update", ""); w.Code != 409 || errorOf(t, w) != "node_runtime_busy" {
		t.Errorf("busy: %d %s", w.Code, w.Body)
	}
	ag = &nodeAdminAgent{errs: map[string]error{"node.runtime.start_op": errors.New("socket gone")}}
	if w := nodeAdminServe(t, ag, true, "POST", "/update", ""); w.Code < 500 {
		t.Errorf("agent down: %d", w.Code)
	}
}

func TestAdminNodeVersions_RemoveRefusedWhileAppsUseIt(t *testing.T) {
	ag := &nodeAdminAgent{}
	w := nodeAdminServe(t, ag, true, "DELETE", "/24", "")
	if w.Code != 409 || errorOf(t, w) != "node_version_in_use" || len(ag.calls) != 0 {
		t.Fatalf("24 in use: %d %s, agent calls %v", w.Code, w.Body, ag.calls)
	}
	var body struct{ Apps []string }
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if len(body.Apps) != 2 {
		t.Errorf("apps named: %v", body.Apps)
	}
	if w := nodeAdminServe(t, ag, true, "DELETE", "/22", ""); w.Code != 400 || len(ag.calls) != 0 {
		t.Errorf("22: %d, agent calls %v", w.Code, ag.calls)
	}
	if w := nodeAdminServe(t, ag, true, "DELETE", "/26", ""); w.Code != 204 || ag.calls[0] != "node.runtime.remove" || ag.last["major"] != "26" {
		t.Errorf("26: %d %v %v", w.Code, ag.calls, ag.last)
	}
	// A unit the panel has no row for still runs it: the agent says no.
	held := &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "Node.js 26 is used by 1 app(s)"}
	ag = &nodeAdminAgent{errs: map[string]error{"node.runtime.remove": held}}
	if w := nodeAdminServe(t, ag, true, "DELETE", "/26", ""); w.Code != 409 || errorOf(t, w) != "node_version_conflict" {
		t.Errorf("agent refusal: %d %s", w.Code, w.Body)
	}
}
