package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// nginx_tunables_curves_test.go — the post-quantum TLS switch in Server Settings
// → Nginx. The agent owns /etc/nginx/conf.d/jabali-ssl-curves.conf: it follows
// the switch, rides the same single `nginx -t` gate and rollback as the other
// files, falls back to classical curves once when nginx rejects the PQ group
// (OpenSSL 3.0 hosts), and converges on resync.

// fakeNginx stands in for `nginx -t` and `systemctl reload`. The test run fails
// while failNow reports true. It counts both, so a test can assert that the
// gate ran once (twice on a fallback) and that a rollback never reloaded.
type fakeNginx struct {
	tests, reloads int
}

func fakeNginxFor(t *testing.T, failNow func() bool) *fakeNginx {
	t.Helper()
	f := &fakeNginx{}
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		switch name {
		case "nginx":
			f.tests++
			if failNow() {
				return exec.CommandContext(ctx, "sh", "-c", "echo 'nginx: [emerg] unknown curve' >&2; exit 1")
			}
		case "systemctl":
			f.reloads++
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return f
}

// curvesHoldPQ is what the fake nginx rejects: the PQ line in the curve file,
// the way an OpenSSL 3.0 host fails on an unknown group.
func curvesHoldPQ() bool {
	b, _ := os.ReadFile(nginxSSLCurvesPath)
	return bytes.Contains(b, []byte(sslCurvesPostQuantum))
}

func never() bool { return false }

func applyForCurves(t *testing.T, p nginxTunablesApplyParams) (*nginxTunablesApplyResponse, error) {
	t.Helper()
	raw, _ := json.Marshal(p)
	res, err := nginxTunablesApplyHandler(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	return res.(*nginxTunablesApplyResponse), nil
}

func TestBuildSSLCurvesConf(t *testing.T) {
	pq := buildSSLCurvesConf(true)
	classical := buildSSLCurvesConf(false)
	if !strings.Contains(pq, sslCurvesPostQuantum+"\n") || strings.Contains(pq, "ssl_ecdh_curve X25519:") {
		t.Fatalf("PQ file lacks the PQ line alone:\n%s", pq)
	}
	if !strings.Contains(classical, sslCurvesClassical+"\n") || strings.Contains(classical, "X25519MLKEM768") {
		t.Fatalf("classical file lacks the classical line alone:\n%s", classical)
	}
	if !strings.HasPrefix(pq, "# Managed by jabali (Server Settings → Nginx → post-quantum TLS).\n") {
		t.Fatalf("missing managed header:\n%s", pq)
	}
	// One equal-preference tuple: no "/" separators, which would change the
	// negotiation and bring back the HelloRetryRequest.
	if strings.Contains(sslCurvesPostQuantum, "/") {
		t.Fatalf("PQ line must not use '/' tuple separators: %s", sslCurvesPostQuantum)
	}
}

func TestNginxTunablesApply_CurveFileFollowsSwitch(t *testing.T) {
	tunablesFixture(t, ubuntuStockNginxConf, nil)
	fakeNginxFor(t, never)
	p := pageDefaults()

	p.PostQuantumTLS = true
	res := applyTunables(t, p)
	if !res.PostQuantumActive || res.PostQuantumReason != "" {
		t.Fatalf("switch on: want active with no reason, got %+v", res)
	}
	if got := readFile(t, nginxSSLCurvesPath); got != buildSSLCurvesConf(true) {
		t.Fatalf("switch on: curve file\n%s", got)
	}

	p.PostQuantumTLS = false
	res = applyTunables(t, p)
	if res.PostQuantumActive {
		t.Fatalf("switch off: want inactive, got %+v", res)
	}
	if got := readFile(t, nginxSSLCurvesPath); got != buildSSLCurvesConf(false) {
		t.Fatalf("switch off: curve file\n%s", got)
	}
}

func TestNginxTunablesApply_FallsBackToClassicalWhenPQRejected(t *testing.T) {
	_, fragPath := tunablesFixture(t, ubuntuStockNginxConf, nil)
	fake := fakeNginxFor(t, curvesHoldPQ)
	p := pageDefaults()
	p.PostQuantumTLS = true
	p.ClientMaxBodySize = "100m"

	res := applyTunables(t, p)
	if res.PostQuantumActive {
		t.Fatalf("PQ rejected: want PostQuantumActive=false, got %+v", res)
	}
	if !strings.Contains(res.PostQuantumReason, "unknown curve") {
		t.Fatalf("reason should carry nginx's first line, got %q", res.PostQuantumReason)
	}
	if got := readFile(t, nginxSSLCurvesPath); got != buildSSLCurvesConf(false) {
		t.Fatalf("fallback must leave the classical curve file:\n%s", got)
	}
	if !strings.Contains(readFile(t, fragPath), "client_max_body_size 100m;") {
		t.Fatal("fallback must keep the other staged files")
	}
	if fake.tests != 2 || fake.reloads != 1 {
		t.Fatalf("want 2 nginx -t (PQ, then classical) and 1 reload, got tests=%d reloads=%d", fake.tests, fake.reloads)
	}
}

// Only one retry: when the classical curves also fail, the apply rolls back
// every file, the curve file included, and reports the second failure.
func TestNginxTunablesApply_RollsBackCurveFileWithTheRest(t *testing.T) {
	mainPath, fragPath := tunablesFixture(t, ubuntuStockNginxConf, nil)
	oldFrag := "# old fragment\n"
	oldCurves := buildSSLCurvesConf(true)
	if err := os.WriteFile(fragPath, []byte(oldFrag), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nginxSSLCurvesPath, []byte(oldCurves), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := fakeNginxFor(t, func() bool { return true })
	p := pageDefaults()
	p.PostQuantumTLS = true
	p.ClientMaxBodySize = "100m"
	p.ServerTokens = true

	if _, err := applyForCurves(t, p); err == nil {
		t.Fatal("both nginx -t runs fail: want an error")
	}
	if got := readFile(t, mainPath); got != ubuntuStockNginxConf {
		t.Fatalf("nginx.conf not rolled back:\n%s", got)
	}
	if got := readFile(t, fragPath); got != oldFrag {
		t.Fatalf("fragment not rolled back: %q", got)
	}
	if got := readFile(t, nginxSSLCurvesPath); got != oldCurves {
		t.Fatalf("curve file not restored to the PQ content it held (a second backup would capture the staged file):\n%s", got)
	}
	if fake.tests != 2 || fake.reloads != 0 {
		t.Fatalf("want 2 nginx -t and no reload, got tests=%d reloads=%d", fake.tests, fake.reloads)
	}
}

func TestNginxTunablesApply_CurveFileConvergesOnResync(t *testing.T) {
	tunablesFixture(t, ubuntuStockNginxConf, nil)
	fake := fakeNginxFor(t, never)
	p := pageDefaults()
	p.PostQuantumTLS = true

	first := applyTunables(t, p)
	if first.NoChange || !first.PostQuantumActive {
		t.Fatalf("first apply should change and activate PQ: %+v", first)
	}
	reloads := fake.reloads
	second := applyTunables(t, p)
	if !second.NoChange || !second.PostQuantumActive {
		t.Fatalf("resync with the same state must be no_change and keep PQ: %+v", second)
	}
	if fake.reloads != reloads {
		t.Fatalf("no_change must not reload nginx (reloads %d -> %d)", reloads, fake.reloads)
	}
}

// An existing server carries the classical curve file install.sh wrote. The
// switch defaults on, so the resync must move it to PQ, not treat it as no-op.
func TestNginxTunablesApply_ExistingClassicalFileGoesPostQuantum(t *testing.T) {
	tunablesFixture(t, ubuntuStockNginxConf, nil)
	fake := fakeNginxFor(t, never)
	p := pageDefaults()
	applyTunables(t, p) // switch off: classical file and fragment land

	reloads := fake.reloads
	p.PostQuantumTLS = true
	res := applyTunables(t, p)
	if res.NoChange || !res.PostQuantumActive {
		t.Fatalf("classical -> PQ should change and activate: %+v", res)
	}
	if fake.reloads != reloads+1 {
		t.Fatalf("activating PQ must reload once, reloads %d -> %d", reloads, fake.reloads)
	}
}

// OpenSSL 3.0 host, switch on, classical file already in place from the fallback
// on an earlier apply: nothing else changed, so the retry is a no-op. No reload
// on every boot, and the response still says PQ is off and why.
func TestNginxTunablesApply_ClassicalFallbackConvergesWithoutReload(t *testing.T) {
	tunablesFixture(t, ubuntuStockNginxConf, nil)
	fake := fakeNginxFor(t, curvesHoldPQ)
	p := pageDefaults()
	applyTunables(t, p) // switch off, nginx passes

	reloads, tests := fake.reloads, fake.tests
	p.PostQuantumTLS = true
	res := applyTunables(t, p)
	if !res.NoChange || res.PostQuantumActive || res.PostQuantumReason == "" {
		t.Fatalf("want no_change with PQ inactive and a reason: %+v", res)
	}
	if fake.reloads != reloads {
		t.Fatalf("fallback that changed nothing must not reload (reloads %d -> %d)", reloads, fake.reloads)
	}
	if fake.tests != tests+2 {
		t.Fatalf("want the PQ attempt and the classical retry (2 nginx -t), got %d", fake.tests-tests)
	}
	if got := readFile(t, nginxSSLCurvesPath); got != buildSSLCurvesConf(false) {
		t.Fatalf("curve file must stay classical:\n%s", got)
	}
}
