package phppoolops_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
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

type poolForVersionStore struct {
	pools []models.PHPPool
}

func (s *poolForVersionStore) ListByUserID(context.Context, string) ([]models.PHPPool, error) {
	return s.pools, nil
}

func (s *poolForVersionStore) FindByUserAndVersion(_ context.Context, userID, version string) (*models.PHPPool, error) {
	for i := range s.pools {
		if s.pools[i].UserID == userID && s.pools[i].PHPVersion == version {
			return &s.pools[i], nil
		}
	}
	return nil, repository.ErrNotFound
}

func (s *poolForVersionStore) Create(_ context.Context, pool *models.PHPPool) error {
	s.pools = append(s.pools, *pool)
	return nil
}

func TestPoolForInstalledVersion_DefaultSkipsAgent(t *testing.T) {
	store := &poolForVersionStore{pools: []models.PHPPool{{ID: "default", UserID: "u1", PHPVersion: "8.3"}}}
	pool, created, err := phppoolops.PoolForInstalledVersion(context.Background(), nil, store, "u1", "8.3")
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, "default", pool.ID)
}

func TestPoolForInstalledVersion_ChecksOtherVersionsBeforePoolCreation(t *testing.T) {
	store := &poolForVersionStore{pools: []models.PHPPool{{ID: "default", UserID: "u1", PHPVersion: "8.3"}}}
	ag := agent.NewMockClient().On("php.version.list", map[string]any{"versions": []string{"8.3"}})
	pool, created, err := phppoolops.PoolForInstalledVersion(context.Background(), ag, store, "u1", "8.2")
	assert.Nil(t, pool)
	assert.False(t, created)
	assert.ErrorIs(t, err, phppoolops.ErrPHPVersionNotInstalled)
	assert.Len(t, store.pools, 1)
}
