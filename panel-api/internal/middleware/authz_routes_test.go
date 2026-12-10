//go:build !race

// Runs without -race through make test-sweeps (part of make test): it is a
// behaviour sweep, not a concurrency test, and it dominated the race step.

package middleware_test

// Every admin-only route and every Automation API route is classed in
// authz.RouteClasses as Server or Users (ADR "central authorization"): a
// reseller will later get the Users routes for its own users and never the
// Server ones. A route missing from the table fails, and so does an entry no
// route matches.

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz/authztest"
)

func TestRouteClasses(t *testing.T) {
	if testing.Short() {
		t.Skip("requests every route")
	}
	want := map[string]bool{}
	for _, rt := range harnessRoutes(t) {
		switch {
		case strings.HasPrefix(rt.Path, "/api/v1/internal/"):
			continue
		case strings.HasPrefix(rt.Path, "/api/v1/automation/"):
			want[rt.String()] = true
		default:
			if isAdminRoute(rt, harnessDo(t, rt, authztest.UserA)) {
				want[rt.String()] = true
			}
		}
	}
	if os.Getenv("AUTHZ_ROUTES_PRINT") != "" {
		for _, k := range sortedKeys(want) {
			fmt.Println(k)
		}
	}
	for _, k := range sortedKeys(want) {
		if _, ok := authz.RouteClasses[k]; !ok {
			t.Errorf("%s is admin-only or an Automation API route but has no class: add it to authz.RouteClasses as Server or Users", k)
		}
	}
	for k, c := range authz.RouteClasses {
		if !want[k] {
			t.Errorf("authz.RouteClasses has %q, which no admin-only or Automation API route matches: remove it", k)
		}
		if c != authz.Server && c != authz.Users {
			t.Errorf("%s: class %d is neither Server nor Users", k, c)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
