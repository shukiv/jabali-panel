package phppoolops_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
)

func TestCheckInstalledVersion(t *testing.T) {
	tests := []struct {
		name      string
		agent     *agent.MockClient
		version   string
		want      []string
		wantError error
	}{
		{
			name:    "installed",
			agent:   agent.NewMockClient().On("php.version.list", map[string]any{"versions": []string{"8.3", "8.1"}}),
			version: "8.1",
			want:    []string{"8.3", "8.1"},
		},
		{
			name:      "uninstalled",
			agent:     agent.NewMockClient().On("php.version.list", map[string]any{"versions": []string{"8.3"}}),
			version:   "9.9",
			want:      []string{"8.3"},
			wantError: phppoolops.ErrPHPVersionNotInstalled,
		},
		{
			name:      "agent error",
			agent:     agent.NewMockClient().OnError("php.version.list", errors.New("offline")),
			version:   "8.1",
			wantError: phppoolops.ErrPHPVersionsUnavailable,
		},
		{
			name:      "empty list",
			agent:     agent.NewMockClient().On("php.version.list", map[string]any{"versions": []string{}}),
			version:   "8.1",
			wantError: phppoolops.ErrPHPVersionsUnavailable,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := phppoolops.CheckInstalledVersion(context.Background(), tc.agent, tc.version)
			assert.Equal(t, tc.want, got)
			if tc.wantError != nil {
				assert.ErrorIs(t, err, tc.wantError)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
