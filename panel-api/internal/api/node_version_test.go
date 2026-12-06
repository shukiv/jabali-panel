package api

// ADR-0182: a Node.js app may run on 22 or an installed major.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// nodeListAgent answers node.runtime.list with 22 and 24 installed, 26 not.
type nodeListAgent struct {
	err   error
	calls []string
}

func (a *nodeListAgent) Call(_ context.Context, cmd string, _ any) (json.RawMessage, error) {
	a.calls = append(a.calls, cmd)
	if a.err != nil {
		return nil, a.err
	}
	return json.RawMessage(`{"majors":[{"major":"22","system":true,"installed":true},{"major":"24","installed":true},{"major":"26","installed":false}]}`), nil
}

type nodeVersionApps struct {
	createFakeApps
	setTo string
}

func (f *nodeVersionApps) SetPythonVersion(_ context.Context, _ string, v string) error {
	f.setTo = v
	return nil
}

type nvScheduler struct{ ids []string }

func (s *nvScheduler) Schedule(id string) { s.ids = append(s.ids, id) }

func TestCreate_NodeAppOnAnInstalledMajor(t *testing.T) {
	for _, tc := range []struct {
		version string
		agent   *nodeListAgent
		code    int
		err     string
	}{
		{"24", &nodeListAgent{}, 201, ""},
		{"26", &nodeListAgent{}, 400, "node_version_not_installed"},
		{"20", &nodeListAgent{}, 400, "invalid_node_version"},
		{"24", &nodeListAgent{err: errors.New("agent down")}, 503, "node_versions_unavailable"},
		{"22", &nodeListAgent{err: errors.New("agent down")}, 201, ""},
	} {
		apps := &createFakeApps{}
		domains := &staticFakeDomains{domain: &models.Domain{ID: "dom1", UserID: "u1"}}
		h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Settings: appsOn(), Apps: apps, Domains: domains, Agent: tc.agent}}
		c, w := createCtx(t, nodeCreateBody(func(b map[string]any) { b["node_version"] = tc.version }))
		h.create(c)
		if w.Code != tc.code || (tc.err != "" && errorOf(t, w) != tc.err) {
			t.Errorf("node_version %s (agent err %v): %d %s, want %d %q", tc.version, tc.agent.err, w.Code, w.Body, tc.code, tc.err)
			continue
		}
		if tc.code == 201 && apps.created.PythonVersion != tc.version {
			t.Errorf("stored %q, want %q", apps.created.PythonVersion, tc.version)
		}
	}
}

func putNodeVersionCtx(t *testing.T, version string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	b, _ := json.Marshal(map[string]any{"node_version": version})
	c.Request = httptest.NewRequest("PUT", "/python-apps/app1/node-version", bytes.NewReader(b))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: "app1"}}
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	return c, w
}

func TestPutNodeVersion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		app     models.PythonApp
		version string
		code    int
		err     string
		saved   bool
	}{
		{"move to 24", models.PythonApp{Runtime: "node", PythonVersion: "22"}, "24", 200, "", true},
		{"not installed", models.PythonApp{Runtime: "node", PythonVersion: "22"}, "26", 400, "node_version_not_installed", false},
		{"python app", models.PythonApp{Runtime: "python", PythonVersion: "3.12"}, "24", 400, "not_a_node_app", false},
		{"while building", models.PythonApp{Runtime: "node", PythonVersion: "22", Status: models.PythonAppStatusBuilding}, "24", 409, "build_running", false},
		{"same major", models.PythonApp{Runtime: "node", PythonVersion: "24"}, "24", 200, "", false},
	} {
		app := tc.app
		app.ID, app.UserID, app.DomainID = "app1", "u1", "dom1"
		apps := &nodeVersionApps{createFakeApps: createFakeApps{app: &app}}
		sched := &nvScheduler{}
		h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps, Agent: &nodeListAgent{}, Reconciler: sched}}
		c, w := putNodeVersionCtx(t, tc.version)
		h.putNodeVersion(c)
		if w.Code != tc.code || (tc.err != "" && errorOf(t, w) != tc.err) {
			t.Errorf("%s: %d %s, want %d %q", tc.name, w.Code, w.Body, tc.code, tc.err)
		}
		if saved := apps.setTo != ""; saved != tc.saved || (saved && (apps.setTo != tc.version || len(sched.ids) != 1)) {
			t.Errorf("%s: saved %q scheduled %v, want saved=%v", tc.name, apps.setTo, sched.ids, tc.saved)
		}
	}
}

// Another tenant's app is not found, so its version can't be changed.
func TestPutNodeVersion_OtherOwner(t *testing.T) {
	apps := &nodeVersionApps{createFakeApps: createFakeApps{app: &models.PythonApp{ID: "app1", UserID: "u2", Runtime: "node", PythonVersion: "22"}}}
	h := &pythonAppHandler{cfg: PythonAppHandlerConfig{Apps: apps, Agent: &nodeListAgent{}}}
	c, w := putNodeVersionCtx(t, "24")
	h.putNodeVersion(c)
	if w.Code == 200 || apps.setTo != "" {
		t.Fatalf("another owner's app changed: %d", w.Code)
	}
}

func TestNodeVersions_ListsInstalledWithSystemLabel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		agent *nodeListAgent
		want  string
	}{
		{&nodeListAgent{}, `{"data":[{"major":"22","label":"22 (system)","system":true},{"major":"24","label":"24"}]}`},
		{&nodeListAgent{err: errors.New("down")}, `{"data":[{"major":"22","label":"22 (system)","system":true}]}`},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/python-apps/node-versions", nil)
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
		(&pythonAppHandler{cfg: PythonAppHandlerConfig{Agent: tc.agent}}).nodeVersions(c)
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%d %s, want %s", w.Code, w.Body, tc.want)
		}
	}
}
