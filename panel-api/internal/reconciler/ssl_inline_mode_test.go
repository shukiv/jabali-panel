package reconciler

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestReconcileSSLInline_SkipsAuthoritativeNoneMode(t *testing.T) {
	certs := newFakeSSLCertRepo()
	r := &Reconciler{sslCerts: certs, agent: &fakeAgent{}}

	r.ReconcileSSLInline(context.Background(), &models.Domain{
		ID: "d1", Name: "example.test", SSLMode: models.SSLModeNone, SSLEnabled: true,
	})

	require.Zero(t, certs.createCalls, "SSL mode none must not create an inline certificate")
}
