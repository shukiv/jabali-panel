package reconciler

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func methodsOf(ag *fakeAgent) []string {
	var out []string
	for _, c := range ag.calls {
		out = append(out, c.method)
	}
	return out
}

func mtaStsNoneFixture(t *testing.T, certStatus string) (*Reconciler, *fakeAgent, *fakeDomainRepo, *models.Domain) {
	t.Helper()
	ag := &fakeAgent{}
	dom := &models.Domain{OwnershipState: verifiedOwnership, ID: "d1", Name: "example.com", SSLMode: models.SSLModeNone,
		DocRoot: "/home/u1/domains/example.com/public_html", MTASTSEnabled: true, MTASTSId: 7, MTASTSAppliedId: 7}
	dr := &fakeDomainRepo{domains: map[string]*models.Domain{"d1": dom}}
	sc := newFakeSSLCertRepo()
	cp, kp := "/etc/letsencrypt/live/example.com/fullchain.pem", "/etc/letsencrypt/live/example.com/privkey.pem"
	sc.byDomain["d1"] = &models.SSLCertificate{ID: "c1", DomainID: "d1", Status: certStatus, CertPath: &cp, KeyPath: &kp}
	r := New(dr, nil, ag, slog.Default(), Config{}).WithSSLCerts(sc)
	r.serverSettings = &fakeServerSettingsRepo{settings: &models.ServerSettings{Hostname: "host.example.com", AdminEmail: "admin@example.com"}}
	return r, ag, dr, dom
}

// Mode none on a domain with MTA-STS on takes the MTA-STS site down BEFORE the
// certificate is revoked, and clears the applied id.
func TestReconcileSSL_NoneDisablesMTAStsBeforeRevoke(t *testing.T) {
	r, ag, dr, dom := mtaStsNoneFixture(t, models.SSLStatusIssued)

	r.reconcileSSLForDomain(context.Background(), dom)

	got := methodsOf(ag)
	disable, revoke := -1, -1
	for i, m := range got {
		if m == "mail.mtasts.disable" && disable < 0 {
			disable = i
		}
		if m == "ssl.revoke" && revoke < 0 {
			revoke = i
		}
	}
	require.GreaterOrEqual(t, disable, 0, "calls: %v", got)
	require.GreaterOrEqual(t, revoke, 0, "calls: %v", got)
	require.Less(t, disable, revoke, "MTA-STS must go before the certificate: %v", got)
	require.Equal(t, uint64(0), dr.domains["d1"].MTASTSAppliedId)
}

// A failed MTA-STS removal leaves the certificate alone for this pass.
func TestReconcileSSL_NoneKeepsCertWhenMTAStsDisableFails(t *testing.T) {
	r, ag, _, dom := mtaStsNoneFixture(t, models.SSLStatusIssued)
	ag.failMethod = "mail.mtasts.disable"

	r.reconcileSSLForDomain(context.Background(), dom)

	require.NotContains(t, methodsOf(ag), "ssl.revoke")
}

// A site rendered with one certificate path is re-rendered when the domain's
// certificate path changes, and taken down when the domain has no certificate.
func TestReconcileMTASts_ReappliesWhenCertPathChanges(t *testing.T) {
	r, dr, sc, _, ag := mtaStsReconcilerForTest(t)
	cp1, kp1 := "/etc/ssl/self/example.com/cert.pem", "/etc/ssl/self/example.com/key.pem"
	sc.byDomain["dom1"] = &models.SSLCertificate{ID: "s1", DomainID: "dom1", Status: models.SSLStatusSelfSigned, CertPath: &cp1, KeyPath: &kp1}
	dom := &models.Domain{ID: "dom1", Name: "example.com", MTASTSEnabled: true, MTASTSId: 5}
	dr.domains["dom1"] = dom

	r.reconcileMTAStsForDomain(context.Background(), dom)
	require.Len(t, ag.calls, 1)

	r.reconcileMTAStsForDomain(context.Background(), dom)
	require.Len(t, ag.calls, 1, "same path: no second apply")

	cp2, kp2 := "/etc/letsencrypt/live/example.com/fullchain.pem", "/etc/letsencrypt/live/example.com/privkey.pem"
	sc.byDomain["dom1"] = &models.SSLCertificate{ID: "s1", DomainID: "dom1", Status: models.SSLStatusIssued, CertPath: &cp2, KeyPath: &kp2}
	r.reconcileMTAStsForDomain(context.Background(), dom)
	require.Len(t, ag.calls, 2)
	require.Equal(t, "mail.mtasts.apply", ag.calls[1].Command)
	require.Equal(t, cp2, ag.calls[1].Params["ssl_cert"])

	sc.byDomain["dom1"] = &models.SSLCertificate{ID: "s1", DomainID: "dom1", Status: models.SSLStatusRevoked}
	r.reconcileMTAStsForDomain(context.Background(), dom)
	require.Equal(t, "mail.mtasts.disable", ag.calls[len(ag.calls)-1].Command)
	require.Equal(t, uint64(0), dr.domains["dom1"].MTASTSAppliedId)
}

// With a live certificate about to go, the disable runs first even when the
// applied id is 0 (an apply whose outcome the panel never saw can leave a
// site). Once the certificate is revoked and the id is 0, no call is made.
func TestReconcileSSL_NoneDisableCallDependsOnCertAndAppliedId(t *testing.T) {
	r, ag, _, dom := mtaStsNoneFixture(t, models.SSLStatusIssued)
	dom.MTASTSAppliedId = 0
	r.reconcileSSLForDomain(context.Background(), dom)
	got := methodsOf(ag)
	require.Equal(t, "mail.mtasts.disable", got[0], "calls: %v", got)
	require.Contains(t, got, "ssl.revoke")

	r, ag, _, dom = mtaStsNoneFixture(t, models.SSLStatusRevoked)
	dom.MTASTSAppliedId = 0
	r.reconcileSSLForDomain(context.Background(), dom)
	require.NotContains(t, methodsOf(ag), "mail.mtasts.disable")
}
