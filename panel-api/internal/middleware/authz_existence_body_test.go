//go:build !race

// Runs without -race through make test-sweeps (part of make test): it is a
// behaviour sweep, not a concurrency test, and it dominated the race step.

package middleware_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz/authztest"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"github.com/gin-gonic/gin"
)

type bodyExistenceCase struct {
	label, method, path  string
	query, body          string
	bValue, missingValue string
	headers              map[string]string
}

var bodyExistenceID = regexp.MustCompile(`01[0-9A-Z]{24}`)
var bodyStreamKey = regexp.MustCompile(`(?i)("stream_key":"|/api/v1/logs/stream/)[a-f0-9]{32}`)
var bodyExpiry = regexp.MustCompile(`"expires_at":"[^"]+"`)
var bodyPassword = regexp.MustCompile(`"password":"[^"]+"`)

func TestCrossTenantExistenceBody(t *testing.T) {
	if testing.Short() {
		t.Skip("sends three requests for each explicit body/query fixture")
	}
	worldOptions := authztest.WorldOptions{
		VerifiedDomains:  true,
		BWebPushEndpoint: authztest.TenantBWebPushEndpoint,
		PHPVersions:      []string{"8.3"},
	}
	a := func(n string) string { return "01JA" + strings.Repeat("0", 21) + n }
	x := "{X}"
	cases := []bodyExistenceCase{
		{label: "R1 GET /mail/forwarders?domain_id", method: "GET", path: "/api/v1/mail/forwarders", query: "domain_id=" + x},
		{label: "R2 GET /mail/forwarders/domain-scoped?domain_id", method: "GET", path: "/api/v1/mail/forwarders/domain-scoped", query: "domain_id=" + x},
		{label: "R3 GET /mail/shares?domain_id", method: "GET", path: "/api/v1/mail/shares", query: "domain_id=" + x},
		{label: "R4 POST /logs/access body domain_id", method: "POST", path: "/api/v1/logs/access", body: `{"domain_id":"` + x + `","log_type":"access"}`},
		{label: "R5 POST /applications/{A:1}/clone body dest_domain_id", method: "POST", path: "/api/v1/applications/{A:1}/clone", body: `{"dest_domain_id":"` + x + `"}`},
		{label: "R6 POST /python-apps body domain_id", method: "POST", path: "/api/v1/python-apps", body: `{"domain_id":"` + x + `","name":"app","app_root":"/app","python_version":"3.12","entrypoint":"app:app"}`},
		{label: "R7 POST /database-users/{A:1}/grants body database_id", method: "POST", path: "/api/v1/database-users/{A:1}/grants", body: `{"database_id":"` + x + `","grant_level":"ro","privileges":["SELECT"]}`},
		{label: "R8 POST /database-users/{X}/grants body database_id", method: "POST", path: "/api/v1/database-users/" + x + "/grants", body: `{"database_id":"{A:2}","grant_level":"ro","privileges":["SELECT"]}`},
		{label: "R9 POST /database-users/{X}/rotate-password", method: "POST", path: "/api/v1/database-users/" + x + "/rotate-password", body: `{"new_password":"Valid-password-123!"}`},
		{label: "R10 PATCH /database-user-grants/{X}", method: "PATCH", path: "/api/v1/database-user-grants/" + x, body: `{"grant_level":"ro","privileges":["SELECT"]}`},
		{label: "R11 POST /domains/{X}/php-pool body php_version", method: "POST", path: "/api/v1/domains/" + x + "/php-pool", body: `{"php_version":"8.3"}`},
		{label: "R12 POST /domains/{A:1}/php-pool body pool_id", method: "POST", path: "/api/v1/domains/{A:1}/php-pool", body: `{"pool_id":"` + x + `"}`},
		{label: "R13 POST /mailboxes/{A:1}/send-as body grantor_mailbox_id", method: "POST", path: "/api/v1/mailboxes/{A:1}/send-as", body: `{"grantor_mailbox_id":"` + x + `"}`},
		{label: "R14 PUT /mailgroups/{A:1}/members body mailbox_ids", method: "PUT", path: "/api/v1/mailgroups/{A:1}/members", body: `{"mailbox_ids":["` + x + `"]}`},
		{label: "R15 POST /domains/{A:1}/ssl/shared body shared_certificate_id", method: "POST", path: "/api/v1/domains/{A:1}/ssl/shared", body: `{"shared_certificate_id":"` + x + `"}`},
		{label: "R16 POST /sso/phpmyadmin body database_id", method: "POST", path: "/api/v1/sso/phpmyadmin", body: `{"database_id":"` + x + `"}`, headers: map[string]string{"Origin": "http://example.com"}},
		{label: "R17 POST /sso/adminer body database_id", method: "POST", path: "/api/v1/sso/adminer", body: `{"database_id":"` + x + `"}`, headers: map[string]string{"Origin": "http://example.com"}},
		{label: "R18 DELETE /notifications/webpush/subscribe body endpoint", method: "DELETE", path: "/api/v1/notifications/webpush/subscribe", body: `{"endpoint":"{X}"}`, bValue: authztest.TenantBWebPushEndpoint, missingValue: "https://push.example.test/unknown"},
	}
	for i := range cases {
		cases[i].path = replaceBodyTokens(cases[i].path, a, "{X}")
		cases[i].body = replaceBodyTokens(cases[i].body, a, "{X}")
		cases[i].query = replaceBodyTokens(cases[i].query, a, "{X}")
	}

	var goldenLines []string
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			bID := authztest.BPrefix + strings.Repeat("B", 22)
			mID := authztest.MissingPrefix + strings.Repeat("Z", 22)
			if tc.bValue != "" {
				bID = tc.bValue
			}
			if tc.missingValue != "" {
				mID = tc.missingValue
			}
			pathB := replaceBodyTokens(tc.path, a, bID)
			pathM := replaceBodyTokens(tc.path, a, mID)
			bodyB := replaceBodyTokens(tc.body, a, bID)
			bodyM := replaceBodyTokens(tc.body, a, mID)
			queryB := replaceBodyTokens(tc.query, a, bID)
			queryM := replaceBodyTokens(tc.query, a, mID)
			gotB := harnessDoRequest(t, tc.method, appendQuery(pathB, queryB), authztest.UserA, bodyB, tc.headers, worldOptions)
			gotM := harnessDoRequest(t, tc.method, appendQuery(pathM, queryM), authztest.UserA, bodyM, tc.headers, worldOptions)
			gotAdmin := harnessDoRequest(t, tc.method, appendQuery(pathB, queryB), authztest.Admin, bodyB, tc.headers, worldOptions)
			goldenLines = append(goldenLines, fmt.Sprintf("%s  A-other=%d %s  A-missing=%d %s  admin=%d %s", tc.label, gotB.Code, normalizeBody(gotB.Body), gotM.Code, normalizeBody(gotM.Body), gotAdmin.Code, normalizeBody(gotAdmin.Body)))
			if gotB.Code != gotM.Code || normalizeBody(gotB.Body) != normalizeBody(gotM.Body) {
				t.Errorf("tenant A gets different answers for B-owned and missing value: other=%d %s; missing=%d %s", gotB.Code, gotB.Body, gotM.Code, gotM.Body)
			}
		})
	}
	sort.Strings(goldenLines)
	got := strings.Join(goldenLines, "\n") + "\n"
	golden := filepath.Join("testdata", "cross_tenant_body_codes.golden")
	if *updateAuthzCodes {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (write it with -update-authz-codes on the unconverted code)", err)
	}
	if got != string(want) {
		t.Errorf("answers changed in %s; want:\n%s\ngot:\n%s", golden, want, got)
	}
}

func TestCrossTenantExistenceChild(t *testing.T) {
	if testing.Short() {
		t.Skip("requests every multi-id tenant route twice")
	}
	worldOptions := authztest.WorldOptions{
		VerifiedDomains:  true,
		BWebPushEndpoint: authztest.TenantBWebPushEndpoint,
	}
	for _, rt := range harnessRoutes(t) {
		if skipHarness(rt.Path) || strings.HasPrefix(rt.Path, "/api/v1/admin/") || pathParamCount(rt.Path) < 2 {
			continue
		}
		route := rt
		t.Run(route.String(), func(t *testing.T) {
			aPath := childPath(route.Path, false)
			asTenant := harnessDoPathWithOptions(t, route.Method, aPath, authztest.UserA, worldOptions)
			if isAdminRoute(route, asTenant) {
				t.Skip("admin-only route")
			}
			other := harnessDoPathWithOptions(t, route.Method, childPath(route.Path, true), authztest.UserA, worldOptions)
			missing := harnessDoPathWithOptions(t, route.Method, childMissingPath(route.Path), authztest.UserA, worldOptions)
			if other.Code != missing.Code || normID(other.Body) != normID(missing.Body) {
				t.Errorf("tenant A gets different answers for B-owned last path id and missing id: other=%d %s; missing=%d %s", other.Code, other.Body, missing.Code, missing.Body)
			}
		})
	}
}

func harnessDoRequest(t *testing.T, method, path, user, body string, headers map[string]string, options authztest.WorldOptions) harnessResult {
	t.Helper()
	r, w, err := authztest.NewRouterWithOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	var res harnessResult
	defer middleware.SetRequireAdminDeniedHook(func(*gin.Context) { res.Denied = true })()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, "http://example.com"+path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+authztest.Token(user))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	res.Code, res.Body, res.Calls = rec.Code, rec.Body.String(), w.Calls()
	return res
}

func harnessDoPathWithOptions(t *testing.T, method, path, user string, options authztest.WorldOptions) harnessResult {
	t.Helper()
	r, w, err := authztest.NewRouterWithOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	var res harnessResult
	defer middleware.SetRequireAdminDeniedHook(func(*gin.Context) { res.Denied = true })()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+authztest.Token(user))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	res.Code, res.Body, res.Calls = rec.Code, rec.Body.String(), w.Calls()
	return res
}

func appendQuery(path, query string) string {
	if query == "" {
		return path
	}
	return path + "?" + query
}

func replaceBodyTokens(s string, a func(string) string, x string) string {
	for i := 1; i <= 9; i++ {
		token := fmt.Sprintf("{A:%d}", i)
		s = strings.ReplaceAll(s, token, a(fmt.Sprint(i)))
	}
	return strings.ReplaceAll(s, "{X}", x)
}

func normalizeBodyIDs(s string) string { return bodyExistenceID.ReplaceAllString(s, "<id>") }

func normalizeBody(s string) string {
	s = normalizeBodyIDs(s)
	s = bodyStreamKey.ReplaceAllString(s, `${1}<stream>`)
	s = bodyExpiry.ReplaceAllString(s, `"expires_at":"<time>"`)
	s = bodyPassword.ReplaceAllString(s, `"password":"<secret>"`)
	return s
}

func pathParamCount(path string) int {
	n := 0
	for _, part := range strings.Split(path, "/") {
		if strings.HasPrefix(part, ":") || strings.HasPrefix(part, "*") {
			n++
		}
	}
	return n
}

func childPath(path string, lastB bool) string { return fillChildPath(path, lastB, false) }
func childMissingPath(path string) string      { return fillChildPath(path, false, true) }
func fillChildPath(path string, lastB, missing bool) string {
	parts := strings.Split(path, "/")
	seen, total := 0, pathParamCount(path)
	for i, part := range parts {
		if !strings.HasPrefix(part, ":") && !strings.HasPrefix(part, "*") {
			continue
		}
		seen++
		prefix := "01JA"
		if seen == total {
			if missing {
				prefix = authztest.MissingPrefix
			} else if lastB {
				prefix = authztest.BPrefix
			}
		}
		parts[i] = prefix + strings.Repeat("0", 22)
	}
	return strings.Join(parts, "/")
}
