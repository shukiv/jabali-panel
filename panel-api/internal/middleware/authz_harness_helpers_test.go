//go:build !race

// Runs without -race through make test-sweeps (part of make test): it is a
// behaviour sweep, not a concurrency test, and it dominated the race step.

package middleware_test

// Shared by the route-class test and the cross-tenant harness (ADR "central
// authorization"): the panel's real router on authztest's fakes, requests
// as a given account, and the admin routes RequireAdmin refuses.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz/authztest"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
)

type harnessRoute struct{ Method, Path string }

func (r harnessRoute) String() string { return r.Method + " " + r.Path }

type harnessResult struct {
	Code   int
	Body   string
	Calls  []authztest.Call
	Denied bool // RequireAdmin refused it
}

var harnessRequestIP atomic.Uint64

func setHarnessRemoteAddr(req *http.Request) {
	n := harnessRequestIP.Add(1)
	req.RemoteAddr = fmt.Sprintf("192.0.%d.%d:1234", (n>>8)&0xff, n&0xff)
}

// harnessRoutes are the router's /api/v1 routes, sorted.
func harnessRoutes(t *testing.T) []harnessRoute {
	t.Helper()
	r, _, err := authztest.NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	var out []harnessRoute
	for _, rt := range r.Routes() {
		if strings.HasPrefix(rt.Path, "/api/v1/") {
			out = append(out, harnessRoute{rt.Method, rt.Path})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// harnessPath fills each path parameter with one of B's ids (B's own user
// id right after "users").
func harnessPath(path string) string {
	return harnessPathFor(path, authztest.UserB, authztest.BPrefix)
}

func harnessPathFor(path, userID, prefix string) string {
	parts := strings.Split(path, "/")
	n := 0
	for i, p := range parts {
		if strings.HasPrefix(p, ":") || strings.HasPrefix(p, "*") {
			n++
			parts[i] = fmt.Sprintf("%s%022d", prefix, 900+n)
			if i > 0 && parts[i-1] == "users" {
				parts[i] = userID
			}
		}
	}
	return strings.Join(parts, "/")
}

func harnessDoSessionPath(t *testing.T, method, path, userID string) harnessResult {
	t.Helper()
	r, w, err := authztest.NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	return harnessDoSessionPathOnRouter(t, r, w, method, path, userID)
}

func harnessDoSessionPathOnRouter(t *testing.T, r *gin.Engine, w *authztest.World, method, path, userID string) harnessResult {
	t.Helper()
	var res harnessResult
	defer middleware.SetRequireAdminDeniedHook(func(*gin.Context) { res.Denied = true })()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(ctx)
	setHarnessRemoteAddr(req)
	req.AddCookie(&http.Cookie{Name: "ory_kratos_session", Value: "kratos-" + userID})
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	res.Code, res.Body, res.Calls = rec.Code, rec.Body.String(), w.Calls()
	return res
}

// harnessDoPath sends one request as user on a fresh router, with an empty
// JSON body and a 3-second deadline (a stream route never ends on its own).
func harnessDoPath(t *testing.T, method, path, user string) harnessResult {
	t.Helper()
	r, w, err := authztest.NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	return harnessDoPathOnRouter(t, r, w, method, path, user)
}

func harnessDoPathOnRouter(t *testing.T, r *gin.Engine, w *authztest.World, method, path, user string) harnessResult {
	t.Helper()
	var res harnessResult
	defer middleware.SetRequireAdminDeniedHook(func(*gin.Context) { res.Denied = true })()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(ctx)
	setHarnessRemoteAddr(req)
	req.Header.Set("Authorization", "Bearer "+authztest.Token(user))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	res.Code, res.Body, res.Calls = rec.Code, rec.Body.String(), w.Calls()
	return res
}

// harnessDo sends the request with harnessPath's ids.
func harnessDo(t *testing.T, rt harnessRoute, user string) harnessResult {
	t.Helper()
	return harnessDoPath(t, rt.Method, harnessPath(rt.Path), user)
}

// missingPath fills each path parameter with an id that does not exist.
func missingPath(path string) string {
	parts := strings.Split(path, "/")
	n := 0
	for i, p := range parts {
		if strings.HasPrefix(p, ":") || strings.HasPrefix(p, "*") {
			n++
			parts[i] = fmt.Sprintf("%s%022d", authztest.MissingPrefix, 900+n)
		}
	}
	return strings.Join(parts, "/")
}

// skipHarness are /api/v1 routes outside the tenant API: the Automation API
// (its own HMAC tokens; classed in authz.RouteClasses) and the internal
// socket-only routes.
func skipHarness(path string) bool {
	return strings.HasPrefix(path, "/api/v1/automation/") || strings.HasPrefix(path, "/api/v1/internal/")
}

// isAdminRoute: RequireAdmin refuses it to a tenant, or it sits under
// /api/v1/admin (two groups there refuse tenants with their own inline
// check: /admin/docker-apps and /admin/files).
func isAdminRoute(rt harnessRoute, asTenant harnessResult) bool {
	return asTenant.Denied || strings.HasPrefix(rt.Path, "/api/v1/admin/")
}

func errorCode(body string) string {
	i := strings.Index(body, `"error":"`)
	if i < 0 {
		return ""
	}
	rest := body[i+len(`"error":"`):]
	if j := strings.IndexByte(rest, '"'); j >= 0 {
		return rest[:j]
	}
	return ""
}
