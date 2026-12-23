package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ecPairPEM returns a self-signed ECDSA cert for dnsName and its key as PEM.
func ecPairPEM(t *testing.T, dnsName string) (certPEM, keyPEM string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	kb, err := x509.MarshalECPrivateKey(priv)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
}

// A cert uploaded with an unrelated EC key is refused before the agent is
// called, and a matching EC pair still installs.
func TestInstallCustomDomainCert_MismatchedECKey_NoAgentCall(t *testing.T) {
	certPEM, _ := ecPairPEM(t, "site.example.com")
	_, otherKey := ecPairPEM(t, "site.example.com")
	ag := &ccAgent{}
	_, err := InstallCustomDomainCert(context.Background(), ccDeps(ag, &ccDomains{}, &ccSSL{}),
		&models.Domain{ID: "d1", Name: "site.example.com"}, certPEM, otherKey, nil)
	if !errors.Is(err, ErrCustomCertInvalid) {
		t.Fatalf("expected ErrCustomCertInvalid, got %v", err)
	}
	if len(ag.calls) != 0 {
		t.Errorf("a mismatched pair must never reach the agent, got %v", ag.calls)
	}

	goodCert, goodKey := ecPairPEM(t, "site.example.com")
	if _, err := InstallCustomDomainCert(context.Background(), ccDeps(&ccAgent{}, &ccDomains{}, &ccSSL{}),
		&models.Domain{ID: "d1", Name: "site.example.com"}, goodCert, goodKey, nil); err != nil {
		t.Fatalf("matching EC pair must install, got %v", err)
	}
}

// PUT /domains/:id/ssl/custom with a mismatched EC pair answers 400 and makes
// no agent call.
func TestInstallCustomSSL_MismatchedECKey_400NoAgentCall(t *testing.T) {
	dom := &models.Domain{ID: "domain-1", Name: "site.example.com", UserID: "u1", SSLMode: models.SSLModeLE}
	mockDomains := new(MockDomainRepository)
	mockDomains.On("FindByID", mock.Anything, dom.ID).Return(dom, nil)
	ag := &ccAgent{}
	h := newSSLHandler(SSLHandlerConfig{Domains: mockDomains, SSLCerts: new(MockSSLCertificateRepository), Agent: ag})

	certPEM, _ := ecPairPEM(t, "site.example.com")
	_, otherKey := ecPairPEM(t, "site.example.com")
	body := []byte(`{"cert_pem":` + jsonQuote(certPEM) + `,"key_pem":` + jsonQuote(otherKey) + `}`)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: dom.ID}}
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/domains/domain-1/ssl/custom", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true})
	h.installCustomSSL(c)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Empty(t, ag.calls, "a mismatched pair must not reach the agent")
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
