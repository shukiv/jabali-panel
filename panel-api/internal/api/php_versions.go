package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// systemCallTimeout bounds agent calls for system endpoints. Generous
// because service.list probes multiple units sequentially.
const phpVersionCallTimeout = 10 * time.Second

// adminActionTimeout bounds admin-only install/reload operations.
const adminActionTimeout = 5 * time.Minute

// ioncubeFetchTimeout bounds the panel-api download of the ionCube loaders
// tarball (~29 MB) before the .so is extracted, verified, and handed to the
// agent. Generous for a slow link; the fetch runs inside the admin action.
const ioncubeFetchTimeout = 2 * time.Minute

// reloadTimeout bounds the reload operation specifically.
const reloadTimeout = 30 * time.Second

// RegisterPHPVersionRoutes mounts GET /php/versions under the given router group.
// The group is expected to already carry RequireAuth middleware. This endpoint
// is available to all authenticated users (admin and non-admin) since they both
// need to select PHP versions for their domains.
func RegisterPHPVersionRoutes(rg *gin.RouterGroup, cli agent.AgentInterface) {
	php := rg.Group("/php")

	php.GET("/versions", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), phpVersionCallTimeout)
		defer cancel()

		raw, err := cli.Call(ctx, "php.version.list", nil)
		if err != nil {
			status, body := translateAgentError(err)
			c.JSON(status, body)
			return
		}
		c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
	})
}

// RegisterPHPVersionAdminRoutes mounts admin-only PHP version management routes.
// The group is expected to carry RequireAuth and RequireAdmin middleware. The
// settings repo is used for the DB-backed default PHP version — the agent
// reports one it computes locally, but the authoritative default lives in
// server_settings.default_php_version and is overridden into the response.
// settingsRepo may be nil during tests that only mock the agent; in that
// case the agent's value is surfaced unmodified. poolRepo and userRepo back
// the "move existing accounts" option of the default-version route (GH #2698);
// nil disables that option only.
func RegisterPHPVersionAdminRoutes(rg *gin.RouterGroup, cli agent.AgentInterface, settingsRepo repository.ServerSettingsRepository, poolRepo repository.PHPPoolRepository, userRepo repository.UserRepository) {
	php := rg.Group("/php")

	// GET /php/versions/status — return full version matrix. Server-owned
	// default_php_version (from server_settings) wins over whatever the
	// agent reports so admins see the same default the reconciler uses.
	// default_accounts counts the accounts whose default pool is on each
	// version, for the "also move N accounts" prompt (GH #2698).
	php.GET("/versions/status", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), phpVersionCallTimeout)
		defer cancel()

		raw, err := cli.Call(ctx, "php.version.status", nil)
		if err != nil {
			status, body := translateAgentError(err)
			c.JSON(status, body)
			return
		}

		var defaultAccounts map[string]int
		if poolRepo != nil {
			// Soft-fail like the settings lookup below: the page still loads.
			if counts, cErr := phppoolops.CountDefaultPoolsByVersion(ctx, poolRepo); cErr == nil {
				defaultAccounts = counts
			}
		}
		if settingsRepo == nil && defaultAccounts == nil {
			c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
			return
		}
		var settings *models.ServerSettings
		if settingsRepo != nil {
			s, sErr := settingsRepo.Get(ctx)
			if sErr == nil && s != nil && s.DefaultPHPVersion != "" {
				settings = s
			}
		}
		if settings == nil && defaultAccounts == nil {
			// Soft-fail: fall back to the agent's report. Surfacing a
			// 500 here would break the PHP admin page over a non-critical
			// discrepancy.
			c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
			return
		}
		var parsed map[string]any
		if jErr := json.Unmarshal(raw, &parsed); jErr != nil {
			c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
			return
		}
		if settings != nil {
			parsed["default_version"] = settings.DefaultPHPVersion
		}
		if defaultAccounts != nil {
			parsed["default_accounts"] = defaultAccounts
		}
		c.JSON(http.StatusOK, parsed)
	})

	// POST /php/versions/:version/default — set the server-wide default.
	// Only accepts versions that are currently installed AND FPM-running
	// so we don't leave new users pointing at a broken version.
	// Body (optional): {"move_existing": true} also switches every account whose
	// default pool is on the old default to this version (GH #2698). Without it,
	// existing accounts keep their version. When version already was the
	// default, "note" says so and names the versions accounts are on.
	php.POST("/versions/:version/default", func(c *gin.Context) {
		version := c.Param("version")
		if !isVersionSupported(version) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported version: " + version})
			return
		}
		var req setDefaultPHPRequest
		if err := decodeStrictJSON(c, &req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
			return
		}
		if settingsRepo == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "settings repository not configured"})
			return
		}
		if req.MoveExisting && (poolRepo == nil || userRepo == nil) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "pool repository not configured"})
			return
		}

		statusCtx, statusCancel := context.WithTimeout(c.Request.Context(), phpVersionCallTimeout)
		defer statusCancel()
		statusRaw, sErr := cli.Call(statusCtx, "php.version.status", nil)
		if sErr != nil {
			status, body := translateAgentError(sErr)
			c.JSON(status, body)
			return
		}
		var statusResp struct {
			Versions []phppoolops.VersionState `json:"versions"`
		}
		if err := json.Unmarshal(statusRaw, &statusResp); err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "could not parse agent response"})
			return
		}
		if !phppoolops.ReadyForDefault(statusResp.Versions, version) {
			c.JSON(http.StatusConflict, gin.H{"error": "version " + version + " is not installed and running"})
			return
		}

		settings, gErr := settingsRepo.Get(c.Request.Context())
		if gErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "load settings: " + gErr.Error()})
			return
		}
		if settings == nil {
			settings = &models.ServerSettings{ID: 1}
		}
		deps := phppoolops.DefaultVersionDeps{Settings: settingsRepo, Pools: poolRepo, Users: userRepo}
		from := phppoolops.MoveSource(settings) // SetServerDefault overwrites the saved default
		moved, skipped, setErr := phppoolops.SetServerDefault(c.Request.Context(), deps, settings, version, req.MoveExisting)
		if setErr != nil {
			slog.ErrorContext(c.Request.Context(), "set default php version", "version", version, "move_existing", req.MoveExisting, "error", setErr)
			c.JSON(http.StatusInternalServerError, gin.H{"error": setErr.Error()})
			return
		}
		if !req.MoveExisting {
			c.JSON(http.StatusOK, gin.H{"default_version": version})
			return
		}
		resp := gin.H{"default_version": version, "moved": moved, "skipped": skipped}
		// The page hides "Set default" on the current default, so only a
		// direct API call gets here with nothing to move.
		if note := phppoolops.AlreadyDefaultHint(c.Request.Context(), poolRepo, from, version); note != "" {
			resp["note"] = note
		}
		c.JSON(http.StatusOK, resp)
	})

	// POST /php/versions/:version/install — install a PHP version
	php.POST("/versions/:version/install", func(c *gin.Context) {
		version := c.Param("version")

		// Validate version is supported
		if !isVersionSupported(version) {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "unsupported version: " + version,
			})
			return
		}

		// Installing a PHP version (apt: phpX.Y-fpm + ~20 extensions + pool
		// render) can run for several minutes on a slow/contended host and
		// exceed nginx proxy_read_timeout (300s) → the browser sees a 502 even
		// though the install completes (GH #293). Detach it: dispatch the agent
		// install in the background and return 202 immediately; the SPA polls
		// /admin/php/versions/status until the version shows installed.
		release, ok := phpInstalls.TryAcquire(version)
		if !ok {
			c.JSON(http.StatusConflict, gin.H{"error": "install_in_progress", "detail": "PHP " + version + " is already being installed"})
			return
		}
		// gin reuses c for the next request once this handler returns, so
		// the install takes the request's context now, not from c later.
		reqCtx := context.WithoutCancel(c.Request.Context())
		go func() {
			defer release()
			bgctx, cancel := context.WithTimeout(reqCtx, 30*time.Minute)
			defer cancel()
			if _, err := cli.Call(bgctx, "php.version.install", map[string]string{"version": version}); err != nil {
				slog.Warn("php.version.install failed", "version", version, "err", err)
			}
		}()
		c.JSON(http.StatusAccepted, gin.H{"status": "installing", "version": version})
	})

	// DELETE /php/versions/:version — uninstall a PHP version
	php.DELETE("/versions/:version", func(c *gin.Context) {
		version := c.Param("version")

		if !isVersionSupported(version) {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "unsupported version: " + version,
			})
			return
		}

		// Refuse to uninstall the current default PHP version. The
		// reconciler wires every existing FPM pool through this version
		// at start; removing it strands every pool. Operator must flip
		// the default first.
		if settingsRepo != nil {
			settings, sErr := settingsRepo.Get(c.Request.Context())
			if sErr == nil && settings != nil && settings.DefaultPHPVersion == version {
				c.JSON(http.StatusConflict, gin.H{
					"error":  "default_version_protected",
					"detail": "cannot uninstall the current default PHP version; change the default first",
				})
				return
			}
		}

		ctx, cancel := context.WithTimeout(c.Request.Context(), adminActionTimeout)
		defer cancel()

		raw, err := cli.Call(ctx, "php.version.uninstall", map[string]string{"version": version})
		if err != nil {
			status, body := translateAgentError(err)
			c.JSON(status, body)
			return
		}
		// Defense-in-depth (GH #187): the agent already errors when the
		// version survives the purge, but never report success if the
		// response still flags it installed — that was the silent-failure.
		var resp struct {
			Installed bool `json:"installed"`
		}
		if uerr := json.Unmarshal(raw, &resp); uerr == nil && resp.Installed {
			c.JSON(http.StatusInternalServerError, gin.H{
				"error":  "uninstall_incomplete",
				"detail": "PHP version is still installed after the uninstall — check for held packages",
			})
			return
		}
		c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
	})

	// POST /php/versions/:version/reload — reload a PHP-FPM service
	php.POST("/versions/:version/reload", func(c *gin.Context) {
		version := c.Param("version")

		// Validate version is supported
		if !isVersionSupported(version) {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "unsupported version: " + version,
			})
			return
		}

		ctx, cancel := context.WithTimeout(c.Request.Context(), reloadTimeout)
		defer cancel()

		raw, err := cli.Call(ctx, "php.version.reload", map[string]string{"version": version})
		if err != nil {
			status, body := translateAgentError(err)
			c.JSON(status, body)
			return
		}
		c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
	})
}

// isVersionSupported checks if a version is in the supported list.
// Must match the list in panel-agent/internal/commands/php_version_status.go

func isVersionSupported(version string) bool {
	return phppoolops.IsSupportedPHPVersion(version)
}

// setDefaultPHPRequest is the optional body of POST /php/versions/:version/default.
type setDefaultPHPRequest struct {
	MoveExisting bool `json:"move_existing"`
}

// decodeStrictJSON reads an optional JSON body into v. An empty body leaves v
// unchanged. Unknown fields, a wrong type, trailing data or a body over 1 KiB
// is an error.
func decodeStrictJSON(c *gin.Context, v any) error {
	if c.Request.Body == nil {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after JSON body")
	}
	return nil
}
