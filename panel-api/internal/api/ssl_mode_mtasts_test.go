package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Turning TLS off is refused while MTA-STS is on, and nothing is mutated.
func TestDisableSSL_MTASTSOnRefused(t *testing.T) {
	dom := &models.Domain{ID: "domain-1", Name: "site.example.com", UserID: "u1", SSLMode: models.SSLModeLE, MTASTSEnabled: true}
	h, _, mockCerts, sched := newParityHandler(dom, nil, nil)

	c, w := callParity(h, "DELETE", "domain-1", (*sslHandler).disableSSL)

	require.Equal(t, http.StatusUnprocessableEntity, c.Writer.Status())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "ssl_mode_none_mta_sts_on", body["error"])
	require.Empty(t, sched.scheduled)
	mockCerts.AssertNotCalled(t, "UpdateStatus", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestDisableSSL_MTASTSOffAllowed(t *testing.T) {
	dom := &models.Domain{ID: "domain-1", Name: "site.example.com", UserID: "u1", SSLMode: models.SSLModeLE}
	h, _, mockCerts, sched := newParityHandler(dom, nil, nil)
	mockCerts.On("FindByDomainID", mock.Anything, "domain-1").Return(nil, repository.ErrNotFound)

	c, _ := callParity(h, "DELETE", "domain-1", (*sslHandler).disableSSL)

	require.Equal(t, http.StatusAccepted, c.Writer.Status())
	require.Equal(t, []string{"domain-1"}, sched.scheduled)
}
