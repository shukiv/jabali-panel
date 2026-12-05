package settingsops

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// TestExchangeEffect_Wire_Golden pins the mail.exchange.apply wire the save, the
// CLI and the reconciler share, both ways, and that an unchanged switch sends
// nothing.
func TestExchangeEffect_Wire_Golden(t *testing.T) {
	off, on := &models.ServerSettings{}, &models.ServerSettings{MailExchangeEnabled: true}

	require.Nil(t, ExchangeEffect(off, &models.ServerSettings{}))
	require.Nil(t, ExchangeEffect(on, &models.ServerSettings{MailExchangeEnabled: true}))

	for _, tc := range []struct {
		before, after *models.ServerSettings
		want          bool
	}{{off, on, true}, {on, off, false}} {
		call := ExchangeEffect(tc.before, tc.after)
		require.NotNil(t, call)
		require.Equal(t, "mail.exchange.apply", call.Method)
		require.Equal(t, 30*time.Second, call.Timeout)
		require.Equal(t, map[string]any{"enabled": tc.want}, call.Params)
	}
}
