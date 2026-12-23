//go:build !race

// Runs without -race through make test-sweeps (part of make test): it is a
// behaviour sweep, not a concurrency test, and it dominated the race step.

package middleware_test

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz/authztest"
)

var updateAuthzCodes = flag.Bool("update-authz-codes", false, "rewrite testdata/cross_tenant_codes_*.golden")

// crossTenantCodes pins the answer each tenant route of one area gives to
// tenant A (with B's ids in the path), to B (the owner) and to an admin. A
// conversion to authz must keep every status code and error, so the golden
// is written once on the unconverted code and never rewritten by the
// conversion PR itself.
func crossTenantCodes(t *testing.T, area string, prefixes ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("requests every route of the area three times")
	}
	var lines []string
	for _, rt := range harnessRoutes(t) {
		if skipHarness(rt.Path) || !underAny(rt.Path, prefixes) {
			continue
		}
		a := harnessDo(t, rt, authztest.UserA)
		b := harnessDo(t, rt, authztest.UserB)
		admin := harnessDo(t, rt, authztest.Admin)
		lines = append(lines, fmt.Sprintf("%s  A=%d %s  B=%d %s  admin=%d %s",
			rt, a.Code, errorCode(a.Body), b.Code, errorCode(b.Body), admin.Code, errorCode(admin.Body)))
	}
	if len(lines) == 0 {
		t.Fatalf("no route under %v", prefixes)
	}
	sort.Strings(lines)
	got := strings.Join(lines, "\n") + "\n"

	golden := filepath.Join("testdata", "cross_tenant_codes_"+area+".golden")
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
		t.Errorf("an answer changed in %s; want:\n%s\ngot:\n%s", golden, want, got)
	}
}

func underAny(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

func TestCrossTenantCodes_Domains(t *testing.T) {
	crossTenantCodes(t, "domains", "/api/v1/domains", "/api/v1/dns", "/api/v1/ssl-certificates")
}

func TestCrossTenantCodes_Databases(t *testing.T) {
	crossTenantCodes(t, "databases", "/api/v1/databases", "/api/v1/database-users", "/api/v1/database-user-grants", "/api/v1/sso/phpmyadmin", "/api/v1/sso/adminer")
}

func TestCrossTenantCodes_Mail(t *testing.T) {
	crossTenantCodes(t, "mail", "/api/v1/mailboxes", "/api/v1/mailgroups", "/api/v1/forwarders", "/api/v1/mail", "/api/v1/me/mailboxes")
}

func TestCrossTenantCodes_Files(t *testing.T) {
	crossTenantCodes(t, "files", "/api/v1/files", "/api/v1/admin/files", "/api/v1/cron", "/api/v1/admin/cron", "/api/v1/workers", "/api/v1/admin/workers", "/api/v1/me/ftp-accounts", "/api/v1/ssh-keys", "/api/v1/terminal", "/api/v1/shared-resources")
}

func TestCrossTenantCodes_Apps(t *testing.T) {
	crossTenantCodes(t, "apps", "/api/v1/applications", "/api/v1/docker-apps", "/api/v1/admin/docker-apps", "/api/v1/python-apps", "/api/v1/php-pools")
}

func TestCrossTenantCodes_Rest(t *testing.T) {
	crossTenantCodes(t, "rest", "/api/v1/logs", "/api/v1/notifications", "/api/v1/users", "/api/v1/admin/users", "/api/v1/me", "/api/v1/reseller")
}

func TestResellerRoutesRespectCustomerOwnership(t *testing.T) {
	r, w, err := authztest.NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range harnessRoutes(t) {
		if !underAny(rt.Path, []string{"/api/v1/reseller"}) {
			continue
		}
		for _, actor := range []string{authztest.UserA, authztest.Admin} {
			got := harnessDoPathOnRouter(t, r, w, rt.Method, harnessPath(rt.Path), actor)
			if got.Code != 403 || errorCode(got.Body) != "forbidden" {
				t.Errorf("%s as %s: got %d %s, want 403 forbidden", rt, actor, got.Code, got.Body)
			}
		}
		if strings.Contains(rt.Path, ":id") && rt.Path != "/api/v1/reseller/impersonation/:id" {
			ownID, foreignID := authztest.Customer1, authztest.Customer2
			if strings.HasPrefix(rt.Path, "/api/v1/reseller/packages/") {
				// The reseller's own packages: the id is a package, not a customer.
				ownID, foreignID = authztest.ResellerPackage1, authztest.ResellerPackage2
			}
			foreign := strings.ReplaceAll(rt.Path, ":id", foreignID)
			missing := strings.ReplaceAll(rt.Path, ":id", "01JZ0000000000000000000001")
			gotForeign := harnessDoSessionPathOnRouter(t, r, w, rt.Method, foreign, authztest.Reseller1)
			gotMissing := harnessDoSessionPathOnRouter(t, r, w, rt.Method, missing, authztest.Reseller1)
			if gotForeign.Code != 404 || gotForeign.Body != gotMissing.Body {
				t.Errorf("%s with another reseller's id: got %d %q, missing got %d %q", rt, gotForeign.Code, gotForeign.Body, gotMissing.Code, gotMissing.Body)
			}
			own := strings.ReplaceAll(rt.Path, ":id", ownID)
			gotOwn := harnessDoSessionPathOnRouter(t, r, w, rt.Method, own, authztest.Reseller1)
			if gotOwn.Code == 403 || gotOwn.Code == 404 {
				t.Errorf("%s with its own id: got %d %q", rt, gotOwn.Code, gotOwn.Body)
			}
		} else {
			got := harnessDoSessionPathOnRouter(t, r, w, rt.Method, harnessPath(rt.Path), authztest.Reseller1)
			if got.Code == 403 || got.Code == 404 {
				t.Errorf("%s as reseller: got %d %q", rt, got.Code, got.Body)
			}
		}
	}
}
