package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestCreate_RejectsFolderBaseURI(t *testing.T) {
	for _, tc := range []struct {
		runtime, entrypoint string
	}{
		{"python", "app:app"},
		{"node", "server.js"},
	} {
		t.Run(tc.runtime, func(t *testing.T) {
			apps := &createFakeApps{}
			domains := &staticFakeDomains{domain: &models.Domain{ID: "dom1", UserID: "u1"}}
			ag := agent.NewMockClient()
			ag.On("app.python.versions", map[string]any{"versions": []string{"3.12"}})
			ag.On("node.runtime.list", map[string]any{"majors": []map[string]any{{"major": "24", "installed": true}}})
			h := &pythonAppHandler{cfg: PythonAppHandlerConfig{
				Settings: appsOn(), Apps: apps, Domains: domains, Agent: ag,
			}}
			bodyIn := map[string]any{
				"domain_id": "dom1", "name": "app", "runtime": tc.runtime,
				"app_root": "apps/app", "entrypoint": tc.entrypoint,
				"base_uri": "/home/u/domains/d.example/public_html",
			}
			if tc.runtime == "node" {
				bodyIn["node_version"] = "24"
			} else {
				bodyIn["python_version"] = "3.12"
			}
			c, w := createCtx(t, bodyIn)
			h.create(c)

			if apps.created != nil || len(domains.domain.NginxRules) != 0 {
				t.Error("created an app or proxy rule for a folder path")
			}
			if calls := ag.Calls(); len(calls) != 0 {
				t.Errorf("unexpected agent calls: %v", calls)
			}
			var body struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if w.Code != http.StatusBadRequest || body.Error != "invalid_base_uri" || !strings.Contains(body.Detail, "not a folder") {
				t.Errorf("status %d, error %q, detail %q, want 400 invalid_base_uri with folder guidance", w.Code, body.Error, body.Detail)
			}
		})
	}
}

func TestValidAppBaseURI(t *testing.T) {
	const invalid = "URL path must be a web path like / or /app."
	const folder = "URL path is the web address where the app answers, like / or /app, not a folder. Put the folder in App directory."
	for _, tc := range []struct {
		path, want string
	}{
		{"/", ""},
		{"/app", ""},
		{"/app/", ""},
		{"/api/v1", ""},
		{"/a.b-c_d", ""},
		{"/homepage", ""},
		{"", invalid},
		{"app", invalid},
		{"//", invalid},
		{"/a//b", invalid},
		{"/./a", invalid},
		{"/a/..", invalid},
		{"/home", folder},
		{"/home/", folder},
		{"/home/user/domains/example.co.nz/public_html", folder},
		{"/x y", invalid},
		{"/home/../app", invalid},
	} {
		err := ValidAppBaseURI(tc.path)
		if tc.want == "" {
			if err != nil {
				t.Errorf("ValidAppBaseURI(%q): %v", tc.path, err)
			}
		} else if err == nil || err.Error() != tc.want {
			t.Errorf("ValidAppBaseURI(%q) = %v, want %q", tc.path, err, tc.want)
		}
	}
}
