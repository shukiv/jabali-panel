//go:build !race

// Runs without -race through make test-sweeps (part of make test): it is a
// behaviour sweep, not a concurrency test, and it dominated the race step.

package middleware_test

import (
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz/authztest"
)

var existenceIDRE = regexp.MustCompile(`01J[0-9A-Z]{23}`)

func normID(s string) string { return existenceIDRE.ReplaceAllString(s, "<id>") }

func short(s string) string {
	if len(s) > 160 {
		return s[:160]
	}
	return s
}

// TestCrossTenantExistence calls every tenant route that has an id in its
// path twice as tenant A: once with another account's id, once with an id
// that does not exist. The answer must be the SAME, not necessarily 404, so
// the answer does not reveal that the id exists. The four /users/:id routes
// (GET and PATCH /users/:id, GET /users/:id/usage, POST
// /users/:id/usage/measure-disk) answer 403 for any account id other than the
// caller's own, existing or not, so they pass as they are. There is no
// exception list: a route may not answer another account's id differently
// from a missing one (ADR-0183).
func TestCrossTenantExistence(t *testing.T) {
	if testing.Short() {
		t.Skip("requests every tenant route with a path id twice")
	}
	compared, notFound, differ := 0, 0, 0
	for _, rt := range harnessRoutes(t) {
		if skipHarness(rt.Path) || strings.HasPrefix(rt.Path, "/api/v1/admin/") {
			continue
		}
		if !strings.Contains(rt.Path, ":") && !strings.Contains(rt.Path, "*") {
			continue
		}
		compared++
		got := harnessDo(t, rt, authztest.UserA)
		miss := harnessDoPath(t, rt.Method, missingPath(rt.Path), authztest.UserA)
		if miss.Code == 404 {
			notFound++
		}
		if got.Code == miss.Code && normID(got.Body) == normID(miss.Body) {
			continue
		}
		differ++
		t.Errorf("%s: tenant A gets %d %s for another account's id but %d %s for an id that does not exist; answer both alike so the answer does not reveal that the id exists", rt, got.Code, short(got.Body), miss.Code, short(miss.Body))
	}
	if notFound == 0 {
		t.Fatal("no route answered 404 for a missing id: the fake's MissingPrefix branch is not working")
	}
	t.Logf("compared %d routes, %d answer a missing id with 404, %d differ", compared, notFound, differ)
}
