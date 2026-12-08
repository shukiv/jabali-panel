package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPHPVersionStatus_HappyPath(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	resp, err := phpVersionStatusHandler(ctx, nil)
	require.NoError(t, err)

	result, ok := resp.(phpVersionStatusResponse)
	require.True(t, ok, "response should be phpVersionStatusResponse")

	assert.Equal(t, "8.5", result.DefaultVersion)
	assert.Len(t, result.Versions, len(SupportedPHPVersions))

	// Verify the structure is correct
	for i, detail := range result.Versions {
		assert.Equal(t, SupportedPHPVersions[i], detail.Version)
		// Verify all fields are present (values depend on actual system state)
		assert.NotNil(t, detail.Version)
		assert.NotNil(t, detail.Installed)
		assert.NotNil(t, detail.FPMRunning)
	}
}

func TestSystemCLIPHPVersion(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "php8.4")
	require.NoError(t, os.WriteFile(target, []byte("fixture"), 0o600))
	altDir := filepath.Join(dir, "alt")
	require.NoError(t, os.Mkdir(altDir, 0o700))
	require.NoError(t, os.Symlink("../php8.4", filepath.Join(altDir, "php")))
	chain := filepath.Join(dir, "php")
	require.NoError(t, os.Symlink("alt/php", chain))

	oldBinary := systemPHPBinary
	t.Cleanup(func() { systemPHPBinary = oldBinary })
	systemPHPBinary = chain
	assert.Equal(t, "8.4", systemCLIPHPVersion())

	systemPHPBinary = filepath.Join(dir, "dangling")
	require.NoError(t, os.Symlink("missing", systemPHPBinary))
	assert.Empty(t, systemCLIPHPVersion())

	plainPHP := filepath.Join(dir, "plain", "php")
	require.NoError(t, os.Mkdir(filepath.Dir(plainPHP), 0o700))
	require.NoError(t, os.WriteFile(plainPHP, []byte("fixture"), 0o600))
	systemPHPBinary = filepath.Join(dir, "plain-link")
	require.NoError(t, os.Symlink(plainPHP, systemPHPBinary))
	assert.Empty(t, systemCLIPHPVersion())

	unsupported := filepath.Join(dir, "php9.9")
	require.NoError(t, os.WriteFile(unsupported, []byte("fixture"), 0o600))
	systemPHPBinary = filepath.Join(dir, "unsupported-link")
	require.NoError(t, os.Symlink(unsupported, systemPHPBinary))
	assert.Empty(t, systemCLIPHPVersion())
}

func TestPHPVersionStatus_IncludesSystemCLIVersion(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "php8.4")
	require.NoError(t, os.WriteFile(target, []byte("fixture"), 0o600))
	oldBinary := systemPHPBinary
	t.Cleanup(func() { systemPHPBinary = oldBinary })
	systemPHPBinary = target

	resp, err := phpVersionStatusHandler(context.Background(), nil)
	require.NoError(t, err)
	result, ok := resp.(phpVersionStatusResponse)
	require.True(t, ok)
	assert.Equal(t, "8.4", result.SystemCLIVersion)
}

func TestPHPVersionStatus_WithInvalidParams(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	invalidParams := json.RawMessage(`{invalid json}`)

	_, err := phpVersionStatusHandler(ctx, invalidParams)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse params")
}
