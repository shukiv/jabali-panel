package middleware_test

// The cross-tenant harness (ADR "central authorization"). Every tenant
// route is called on fakes in which every row belongs to tenant B, once as
// B (the owner) and once as tenant A, with each path id one of B's.
//
//   - violation: A's answer holds B's data, or a write or an agent call made
//     for A names B. Allowed only when crossTenantAllowed says why it is
//     safe; that list must only shrink.
//   - proven: A is refused (401, 403, 404) and B is not refused the same way,
//     so the refusal is the ownership check, not a missing fake.
//   - scoped: a route without a path id answers A without B's data.
//   - inconclusive: anything else (both refused alike, a 400 on the empty
//     body, a 5xx from the stub database). Pinned in
//     testdata/cross_tenant_inconclusive.golden; rewrite it with
//     go test ./internal/middleware -run TestCrossTenant -update-authz
//
// Limits: only path ids are attacked, not ids in a body or a query string,
// and only with an empty JSON body.

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz/authztest"
)

var updateAuthzGolden = flag.Bool("update-authz", false, "rewrite testdata/cross_tenant_inconclusive.golden")

const crossTenantGolden = "testdata/cross_tenant_inconclusive.golden"

// crossTenantAllowed are routes the harness reads as a violation that are
// safe, and why. Each entry was checked by hand.
var crossTenantAllowed = map[string]string{
	"DELETE /api/v1/me/egress/requests/:id": "CancelPending(id, userID) deletes only the caller's own pending request (WHERE id = ? AND user_id = ?)",
	"GET /api/v1/files/jobs/:id":            "the agent finds the job by (job id, caller's username), so another user's job is not found",
}

func TestCrossTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("requests every route twice")
	}
	counts := map[string]int{}
	var inconclusive, inlineAdmin []string
	seenViolation := map[string]bool{}
	for _, rt := range harnessRoutes(t) {
		if skipHarness(rt.Path) {
			continue
		}
		a := harnessDo(t, rt, authztest.UserA)
		if isAdminRoute(rt, a) {
			counts["admin"]++
			if !a.Denied {
				inlineAdmin = append(inlineAdmin, rt.String())
			}
			continue
		}
		b := harnessDo(t, rt, authztest.UserB)

		var touched []string
		for _, c := range a.Calls {
			if c.TouchesB() && (c.Kind == "agent" || c.Mutator) {
				touched = append(touched, c.Kind+" "+c.Name)
			}
		}
		leak := strings.Contains(a.Body, authztest.Marker)
		aDenied := a.Code == 401 || a.Code == 403 || a.Code == 404
		bPassed := b.Code != 401 && b.Code != 403 && (b.Code != a.Code || errorCode(b.Body) != errorCode(a.Body))
		switch {
		case leak || len(touched) > 0:
			counts["violation"]++
			seenViolation[rt.String()] = true
			if _, ok := crossTenantAllowed[rt.String()]; !ok {
				t.Errorf("SECURITY: tenant A reached tenant B's data on %s: status %d, B's data in the answer: %v, calls naming B: %v", rt, a.Code, leak, touched)
			}
		case aDenied && bPassed:
			counts["proven"]++
		case a.Code < 300 && !strings.Contains(rt.Path, ":"):
			counts["scoped"]++
		default:
			counts["inconclusive"]++
			inconclusive = append(inconclusive, fmt.Sprintf("%s  A=%d %s  B=%d %s", rt, a.Code, errorCode(a.Body), b.Code, errorCode(b.Body)))
		}
	}
	for route := range crossTenantAllowed {
		if !seenViolation[route] {
			t.Errorf("%s is in crossTenantAllowed but no longer reads as a violation: remove it", route)
		}
	}
	sort.Strings(inconclusive)
	t.Logf("admin-only %d (%d by an inline check, not RequireAdmin), proven %d, scoped %d, inconclusive %d, violations %d (all allowed: %d)",
		counts["admin"], len(inlineAdmin), counts["proven"], counts["scoped"], counts["inconclusive"], counts["violation"], len(crossTenantAllowed))

	got := strings.Join(inconclusive, "\n") + "\n"
	if *updateAuthzGolden {
		if err := os.WriteFile(crossTenantGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(crossTenantGolden)
	if err != nil {
		t.Fatalf("%v (create it with -update-authz)", err)
	}
	if string(want) != got {
		wantSet := map[string]bool{}
		for _, l := range strings.Split(strings.TrimSpace(string(want)), "\n") {
			wantSet[l] = true
		}
		for _, l := range inconclusive {
			if !wantSet[l] {
				t.Errorf("newly inconclusive: %s", l)
			}
			delete(wantSet, l)
		}
		for l := range wantSet {
			t.Errorf("no longer inconclusive as recorded: %s", l)
		}
		t.Errorf("the inconclusive routes changed: if that is expected, rewrite %s with -update-authz", crossTenantGolden)
	}
}
