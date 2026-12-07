package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// phpPoolRemoveParams is the input shape for php.pool.remove.
type phpPoolRemoveParams struct {
	Username string `json:"username"`
	// Slug selects the pool/instance to remove (GH #329). Empty => the legacy
	// per-user default pool (slug == username). A non-empty slug reaps a single
	// versioned master (e.g. "alice-php8.2") and leaves the default pool and
	// the user's shell CLI php untouched.
	Slug string `json:"slug,omitempty"`
}

// phpPoolRemoveResponse is the output shape for php.pool.remove.
type phpPoolRemoveResponse struct {
	Removed int `json:"removed"`
}

func phpPoolRemoveHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p phpPoolRemoveParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate username format.
	if !phpPoolUsernameRegex.MatchString(p.Username) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid username format",
		}
	}

	// Resolve the slug to remove (default pool == username).
	slug := p.Username
	if p.Slug != "" {
		slug = p.Slug
	}
	if !phpPoolSlugRegex.MatchString(slug) || strings.Contains(slug, "..") {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid slug format",
		}
	}
	// Ownership (decision 6): a slug may only be removed for its own account.
	if usernameForSlug(slug) != p.Username {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "slug does not belong to this username",
		}
	}
	isVersioned := slug != p.Username

	// Glob delete pool files for this slug across all versions.
	pattern := fmt.Sprintf("/etc/php/*/fpm/pool.d/jabali-%s.conf", slug)
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("glob failed: %v", err),
		}
	}

	// A stale DB reference can outlive an already-removed pool. When none of
	// the slug's managed files, runtime state, or systemd drop-ins exist, the
	// removal is a no-op: do not run cleanup against unrelated side state.
	fpmConfRoot := os.Getenv("JABALI_FPM_CONFIG_ROOT")
	if fpmConfRoot == "" {
		fpmConfRoot = "/etc/jabali-panel/fpm"
	}
	verPinRoot := os.Getenv("JABALI_PHP_VER_PIN_ROOT")
	if verPinRoot == "" {
		verPinRoot = "/etc/jabali-panel/user-phpver"
	}
	runtimeRoot := os.Getenv("JABALI_PHP_RUN_ROOT")
	if runtimeRoot == "" {
		runtimeRoot = "/run/php"
	}
	dropinDir := filepath.Join(systemdRoot(), fmt.Sprintf("jabali-fpm@%s.service.d", slug))
	artifacts := []string{
		filepath.Join(fpmConfRoot, slug+".conf"),
		filepath.Join(verPinRoot, slug),
		filepath.Join(runtimeRoot, "jabali-"+slug),
		dropinDir,
	}
	hasArtifact := false
	for _, path := range artifacts {
		exists, statErr := pathExists(path)
		if statErr != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("failed to inspect pool path %s: %v", path, statErr)}
		}
		hasArtifact = hasArtifact || exists
	}
	if len(matches) == 0 && !hasArtifact {
		return phpPoolRemoveResponse{Removed: 0}, nil
	}

	// Remove pool files.
	for _, path := range matches {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("failed to remove %s: %v", path, err),
			}
		}
	}

	// Remove per-user FPM config.
	fpmConfPath := filepath.Join(fpmConfRoot, slug+".conf")
	if err := os.Remove(fpmConfPath); err != nil && !os.IsNotExist(err) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to remove per-user fpm config: %v", err),
		}
	}

	// Remove version pin file.
	verPinPath := filepath.Join(verPinRoot, slug)
	if err := os.Remove(verPinPath); err != nil && !os.IsNotExist(err) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to remove version pin: %v", err),
		}
	}

	// Remove the per-user CLI php wrapper (GH #184). Best-effort teardown.
	// The CLI php belongs to the DEFAULT pool only — reaping a versioned pool
	// must never repoint or remove the user's shell php.
	if !isVersioned {
		_ = removeUserCLIPHP(p.Username)
	}

	// Stop + disable the slug's FPM service (if loaded).
	if os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") == "" {
		serviceName := fmt.Sprintf("jabali-fpm@%s.service", slug)
		_ = execCommandContext(ctx, "systemctl", "stop", serviceName).Run()
		_ = execCommandContext(ctx, "systemctl", "disable", "--quiet", serviceName).Run()
		revertDedicatedUnit(ctx, slug)
	}
	removePoolRuntimeDir(slug)

	// The pool's own PHP Defense rules, if its package lifted the exec bans
	// (GH #1701).
	removePoolPHPDefense(slug)
	// Its OPcache sizing ini (GH #2466).
	removePoolOpcacheIni(slug)

	// A versioned slug owns its own systemd drop-in dir; remove it so a reaped
	// version leaves nothing behind (the default pool's drop-in is owned by
	// user.slice.ensure and must be left intact).
	if isVersioned {
		_ = os.RemoveAll(dropinDir)
		if os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") == "" {
			_ = execCommandContext(ctx, "systemctl", "daemon-reload").Run()
		}
	}

	return phpPoolRemoveResponse{
		Removed: len(matches),
	}, nil
}

func pathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func init() {
	Default.Register("php.pool.remove", phpPoolRemoveHandler)
}
