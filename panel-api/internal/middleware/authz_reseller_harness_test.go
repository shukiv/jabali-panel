//go:build !race

package middleware_test

import (
	"net/http"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz/authztest"
)

func TestResellerClassifiedRoutesRemainClosed(t *testing.T) {
	for route, class := range authz.RouteClasses {
		method, path, ok := strings.Cut(route, " ")
		if !ok {
			t.Fatalf("malformed RouteClasses entry %q", route)
		}
		got := harnessDoSessionPath(t, method, harnessPath(path), authztest.Reseller1)
		if got.Code != http.StatusUnauthorized && got.Code != http.StatusForbidden && got.Code != http.StatusNotFound {
			t.Errorf("reseller %s reached classified route %s (class %v): status=%d body=%s", authztest.Reseller1, route, class, got.Code, got.Body)
		}
	}
}

func TestResellerCustomerIDsKeepTenantRouteAnswers(t *testing.T) {
	requireOwnerRoutes := map[string]bool{
		"GET /api/v1/users/:id":                     true,
		"PATCH /api/v1/users/:id":                   true,
		"GET /api/v1/users/:id/usage":               true,
		"POST /api/v1/users/:id/usage/measure-disk": true,
	}
	for _, rt := range harnessRoutes(t) {
		if !requireOwnerRoutes[rt.String()] {
			continue
		}
		baseline := harnessDoSessionPath(t, rt.Method, harnessPath(rt.Path), authztest.UserA)
		for _, tc := range []struct {
			reseller, customer, prefix string
		}{
			{authztest.Reseller1, authztest.Customer1, "01JE"},
			{authztest.Reseller1, authztest.Customer2, "01JG"},
			{authztest.Reseller2, authztest.Customer1, "01JE"},
			{authztest.Reseller2, authztest.Customer2, "01JG"},
		} {
			path := harnessPathFor(rt.Path, tc.customer, tc.prefix)
			got := harnessDoSessionPath(t, rt.Method, path, tc.reseller)
			if got.Code != baseline.Code || errorCode(got.Body) != errorCode(baseline.Body) {
				t.Errorf("%s as %s with customer %s: status/error=%d/%q, tenant A with B ids=%d/%q", rt, tc.reseller, tc.customer, got.Code, errorCode(got.Body), baseline.Code, errorCode(baseline.Body))
			}
		}
	}
}
