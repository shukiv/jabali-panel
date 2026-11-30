package main

import (
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2626: the list names each app's owner and domain, so an admin can pick
// the app id to restart without opening the user's panel. An admin owner has
// no Linux username and shows its email; a row that can't be found shows its id.
func TestWritePythonAppList_NamesOwnerAndDomain(t *testing.T) {
	alice := "alice"
	apps := []*models.PythonApp{
		{ID: "APP1", UserID: "U1", DomainID: "D1", Name: "api", Runtime: "python", PythonVersion: "3.12", AppType: "asgi", BaseURI: "/"},
		{ID: "APP2", UserID: "U2", DomainID: "D2", Name: "web", Runtime: "node", PythonVersion: "22", AppType: "npm", BaseURI: "/app"},
		{ID: "APP3", UserID: "U9", DomainID: "D9", Name: "orphan", Runtime: "python", PythonVersion: "3.11", AppType: "wsgi", BaseURI: "/"},
	}
	users := []models.User{{ID: "U1", Username: &alice}, {ID: "U2", Email: "admin@example.test"}}
	domains := []models.Domain{{ID: "D1", Name: "alice.example"}, {ID: "D2", Name: "admin.example"}}

	var b strings.Builder
	if err := writePythonAppList(&b, apps, users, domains); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("want header + 3 rows, got:\n%s", b.String())
	}
	for i, want := range [][]string{
		{"ID", "USER", "DOMAIN", "NAME"},
		{"APP1", "alice", "alice.example", "api", "py3.12/asgi"},
		{"APP2", "admin@example.test", "admin.example", "web", "node22/npm"},
		{"APP3", "U9", "D9", "orphan"},
	} {
		got := strings.Fields(lines[i])
		for j, w := range want {
			if j >= len(got) || got[j] != w {
				t.Errorf("line %d: got %q, want columns %q", i, lines[i], want)
				break
			}
		}
	}
}

// A Node.js app keeps its version in python_version (ADR-0175), so the list
// has to name the runtime from the app's runtime, not from that column.
func TestPythonAppRuntimeLabel(t *testing.T) {
	cases := []struct {
		app  models.PythonApp
		want string
	}{
		{models.PythonApp{Runtime: "python", PythonVersion: "3.12", AppType: "wsgi"}, "py3.12/wsgi"},
		{models.PythonApp{Runtime: "", PythonVersion: "3.11", AppType: "asgi"}, "py3.11/asgi"},
		{models.PythonApp{Runtime: "node", PythonVersion: "22", AppType: "node"}, "node22/node"},
		{models.PythonApp{Runtime: "node", PythonVersion: "22", AppType: "npm"}, "node22/npm"},
	}
	for _, tc := range cases {
		if got := pythonAppRuntimeLabel(&tc.app); got != tc.want {
			t.Errorf("runtime %q: got %q, want %q", tc.app.Runtime, got, tc.want)
		}
	}
}
