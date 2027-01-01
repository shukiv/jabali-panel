package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nginxrules"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nodeversions"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/pyframeworks"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// PythonAppHandlerConfig wires the Python Application Manager endpoints
// (ADR-0131 / GH #203).
type PythonAppHandlerConfig struct {
	Apps    repository.PythonAppRepository
	Domains repository.DomainRepository
	// Containments refuses to create, start or restart an app while the
	// owner's containment holds the account's sites offline.
	Containments repository.AccountContainmentRepository
	Users        repository.UserRepository
	Packages     repository.PackageRepository
	Settings     repository.ServerSettingsRepository
	Agent        agent.AgentInterface
	Reconciler   interface{ Schedule(id string) }
	// Catalog is the JAB-164 framework marketplace (optional). Drives
	// GET /frameworks and the framework-driven create path.
	Catalog *pyframeworks.Catalog
}

type pythonAppHandler struct{ cfg PythonAppHandlerConfig }

// RegisterPythonAppRoutes mounts /python-apps (authenticated; owner-scoped).
// The Application Manager runs Python apps and, as runtime "node", Node.js apps
// (ADR-0175). Every route needs python_apps_enabled or node_apps_enabled;
// creating an app needs its runtime's own setting.
func RegisterPythonAppRoutes(g *gin.RouterGroup, cfg PythonAppHandlerConfig) {
	h := &pythonAppHandler{cfg: cfg}
	grp := g.Group("/python-apps")
	grp.Use(h.requireEnabled)
	grp.GET("", h.list)
	grp.GET("/versions", h.versions)
	grp.GET("/frameworks", h.frameworks)
	grp.POST("", h.create)
	grp.GET("/:id", h.get)
	grp.DELETE("/:id", h.delete)
	grp.POST("/:id/control", h.control)
	grp.GET("/:id/logs", h.logs)
	grp.GET("/node-versions", h.nodeVersions)
	grp.PUT("/:id/env", h.putEnv)
	grp.PUT("/:id/node-version", h.putNodeVersion)
	grp.PUT("/:id/static", h.putStatic)
}

func (h *pythonAppHandler) requireEnabled(c *gin.Context) {
	if python, node := h.runtimesEnabled(c.Request.Context()); python || node {
		c.Next()
		return
	}
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "python_apps_disabled"})
}

// runtimesEnabled reads the two opt-in settings. Both are off when the
// settings can't be read.
func (h *pythonAppHandler) runtimesEnabled(ctx context.Context) (python, node bool) {
	if h.cfg.Settings == nil {
		return false, false
	}
	s, err := h.cfg.Settings.Get(ctx)
	if err != nil || s == nil {
		return false, false
	}
	return s.PythonAppsEnabled, s.NodeAppsEnabled
}

var (
	baseURIRe    = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
	pyVersionRe  = regexp.MustCompile(`^3\.(?:[0-9]|1[0-9])$`)
	entrypointRe = regexp.MustCompile(`^[A-Za-z0-9_.]+:[A-Za-z0-9_]+$`)
	// Node.js apps (ADR-0175), the same rules as the agent's: a .js/.mjs/.cjs
	// script under the app root with no "." or ".." segment (app type node),
	// or the name of a package.json script (app type npm).
	nodeEntrypointRe = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*\.(js|mjs|cjs)$`)
	npmScriptRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.-]{0,63}$`)
	// GH #878 static split. staticURLRe is a URL path under the mount
	// ("/static", "/static/"); staticRootRe a relative dir under app_root
	// ("public", "app/static"). Whitelists exclude spaces and nginx
	// metacharacters; ".." is checked separately (the segment class admits
	// consecutive dots).
	staticURLRe  = regexp.MustCompile(`^/[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*/?$`)
	staticRootRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*$`)
)

// ValidAppBaseURI checks the URL path where a Python or Node.js app answers.
func ValidAppBaseURI(s string) error {
	const invalid = "URL path must be a web path like / or /app."
	if !baseURIRe.MatchString(s) || strings.Contains(s, "//") {
		return errors.New(invalid)
	}
	for segment := range strings.SplitSeq(s, "/") {
		if segment == "." || segment == ".." {
			return errors.New(invalid)
		}
	}
	if s == "/home" || strings.HasPrefix(s, "/home/") {
		return errors.New("URL path is the web address where the app answers, like / or /app, not a folder. Put the folder in App directory.")
	}
	return nil
}

// validateAssetSplit checks an optional URL->dir asset mapping (GH #878). Both
// fields come together. The rendered location is base_uri+url and the alias
// app_root/root/ — the whitelists guarantee neither can escape the app tree or
// break the vhost. urlField/rootField name the fields for the error messages.
func validateAssetSplit(url, root, urlField, rootField string) error {
	if url == "" && root == "" {
		return nil
	}
	if url == "" || root == "" {
		return fmt.Errorf("%s and %s must be set together", urlField, rootField)
	}
	if !staticURLRe.MatchString(url) || strings.Contains(url, "..") {
		return fmt.Errorf("%s must be a URL path like /static (letters, digits, . _ -)", urlField)
	}
	if !staticRootRe.MatchString(root) || strings.Contains(root, "..") {
		return fmt.Errorf("%s must be a relative directory like public (letters, digits, . _ -)", rootField)
	}
	return nil
}

// validateStaticSplit / validateMediaSplit are the GH #878 static + media
// (Django MEDIA_ROOT) mappings; both use the same rules.
func validateStaticSplit(staticURL, staticRoot string) error {
	return validateAssetSplit(staticURL, staticRoot, "static_url", "static_root")
}

func validateMediaSplit(mediaURL, mediaRoot string) error {
	return validateAssetSplit(mediaURL, mediaRoot, "media_url", "media_root")
}

// loadOwned fetches the app and enforces owner/admin scope.
func (h *pythonAppHandler) loadOwned(c *gin.Context) (*models.PythonApp, bool) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return nil, false
	}
	app, err := h.cfg.Apps.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return nil, false
	}
	if !authz.CanActOnResource(authz.FromClaims(claims), app.UserID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return nil, false
	}
	return app, true
}

func (h *pythonAppHandler) list(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return
	}
	var apps []*models.PythonApp
	var err error
	if authz.ListScope(authz.FromClaims(claims)).All {
		// Admin owner-scope via ?user_id (#483).
		if uid := c.Query("user_id"); uid != "" {
			if !ids.IsValidULID(uid) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user_id"})
				return
			}
			apps, err = h.cfg.Apps.ListByUser(c.Request.Context(), uid)
		} else {
			apps, err = h.cfg.Apps.ListAll(c.Request.Context())
		}
	} else {
		apps, err = h.cfg.Apps.ListByUser(c.Request.Context(), claims.UserID)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": apps})
}

func (h *pythonAppHandler) get(c *gin.Context) {
	app, ok := h.loadOwned(c)
	if !ok {
		return
	}
	env, _ := h.cfg.Apps.ListEnv(c.Request.Context(), app.ID)
	c.JSON(http.StatusOK, gin.H{"app": app, "env": env})
}

// Runtimes of the Application Manager, and the Node.js major an app gets
// when it names none: the host's NodeSource Node.js 22 (ADR-0175). An app
// may also run on an installed major (ADR-0182, nodeversions).
const (
	appRuntimePython = "python"
	appRuntimeNode   = "node"
	nodeAppVersion   = nodeversions.System
)

type createPythonAppRequest struct {
	DomainID string `json:"domain_id" binding:"required"`
	Name     string `json:"name" binding:"required"`
	// Runtime is "python" (the default) or "node" (ADR-0175).
	Runtime string `json:"runtime,omitempty"`
	// PythonVersion is required for runtime python.
	PythonVersion string `json:"python_version,omitempty"`
	// NodeVersion is the Node.js major for runtime node: "22" (the default)
	// or an installed major. Stored in python_version.
	NodeVersion string            `json:"node_version,omitempty"`
	AppRoot     string            `json:"app_root" binding:"required"`
	AppType     string            `json:"app_type"`
	Entrypoint  string            `json:"entrypoint"` // required unless Framework is set
	BaseURI     string            `json:"base_uri"`
	Env         map[string]string `json:"env,omitempty"`
	// Framework, when set, is a marketplace slug (JAB-164). It derives
	// app_type + entrypoint from the catalog and drives the one-shot scaffold.
	Framework string `json:"framework,omitempty"`
	// StaticURL/StaticRoot request a static-asset split (GH #878): nginx
	// serves <base_uri><static_url> from <app_root>/<static_root> instead of
	// proxying. Ignored when Framework is set (the catalog provides them).
	StaticURL  string `json:"static_url,omitempty"`
	StaticRoot string `json:"static_root,omitempty"`
	// MediaURL/MediaRoot: same for user-uploaded media (Django MEDIA_ROOT).
	MediaURL  string `json:"media_url,omitempty"`
	MediaRoot string `json:"media_root,omitempty"`
}

func (h *pythonAppHandler) create(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return
	}
	var req createPythonAppRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": err.Error()})
		return
	}
	if req.Runtime == "" {
		req.Runtime = appRuntimePython
	}
	python, node := h.runtimesEnabled(c.Request.Context())
	switch {
	case req.Runtime == appRuntimePython && !python:
		c.JSON(http.StatusForbidden, gin.H{"error": "python_apps_disabled"})
		return
	case req.Runtime == appRuntimeNode && !node:
		c.JSON(http.StatusForbidden, gin.H{"error": "node_apps_disabled"})
		return
	case req.Runtime != appRuntimePython && req.Runtime != appRuntimeNode:
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_runtime", "detail": "runtime must be python or node"})
		return
	}
	if req.BaseURI == "" {
		req.BaseURI = "/"
	}
	if err := ValidAppBaseURI(req.BaseURI); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_base_uri", "detail": err.Error()})
		return
	}
	if req.Runtime == appRuntimeNode {
		if code, detail := normalizeNodeCreate(&req); code != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": code, "detail": detail})
			return
		}
		if !h.checkNodeVersion(c, req.NodeVersion) {
			return
		}
	}
	// JAB-164: a framework install derives app_type + entrypoint from the
	// catalog entry and carries the static split for the nginx alias.
	var fw *pyframeworks.Entry
	if req.Framework != "" {
		if h.cfg.Catalog == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "framework_catalog_unavailable"})
			return
		}
		fe, ok := h.cfg.Catalog.Get(req.Framework)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "unknown_framework", "detail": req.Framework})
			return
		}
		spec, serr := fe.ResolveCreate()
		if serr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "resolve_framework", "detail": serr.Error()})
			return
		}
		fw = &fe
		req.AppType = spec.AppType
		req.Entrypoint = spec.Entrypoint
		req.StaticURL, req.StaticRoot = spec.StaticURL, spec.StaticRoot
		req.MediaURL, req.MediaRoot = spec.MediaURL, spec.MediaRoot
	}
	if err := validateStaticSplit(req.StaticURL, req.StaticRoot); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_static", "detail": err.Error()})
		return
	}
	if err := validateMediaSplit(req.MediaURL, req.MediaRoot); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_media", "detail": err.Error()})
		return
	}
	if req.AppType == "" {
		req.AppType = "wsgi"
	}
	if req.Runtime == appRuntimePython {
		if code, detail, extra := h.validatePythonCreate(c.Request.Context(), &req, fw); code != "" {
			body := gin.H{"error": code}
			if detail != "" {
				body["detail"] = detail
			}
			for k, v := range extra {
				body[k] = v
			}
			c.JSON(http.StatusBadRequest, body)
			return
		}
	}
	if code := reservedNodeEnv(req.Runtime, req.Env); code != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": code, "detail": "PORT and HOST are set by the panel for a Node.js app"})
		return
	}
	h.createApp(c, claims, &req, fw)
}

// validatePythonCreate checks a runtime python create: the version is
// installed (and new enough for a framework), app_type and entrypoint.
func (h *pythonAppHandler) validatePythonCreate(ctx context.Context, req *createPythonAppRequest, fw *pyframeworks.Entry) (code, detail string, extra gin.H) {
	if !pyVersionRe.MatchString(req.PythonVersion) {
		return "invalid_python_version", "", nil
	}
	// GH #357: reject a version whose interpreter isn't installed on this
	// host, echoing the installed list — instead of accepting it and letting
	// the app die pending→failed at the venv step (which shells out to
	// python<ver>) with a cryptic "Unit not found" on the next Restart.
	if avail, derr := h.installedPythonVersions(ctx); derr == nil && len(avail) > 0 && !containsStr(avail, req.PythonVersion) {
		return "python_version_not_available", "Python " + req.PythonVersion + " is not installed on this server", gin.H{"available": avail}
	}
	// GH #2156: the framework's pinned deps need at least python_min (sic's
	// Django 6 needs 3.12); refuse here rather than fail later inside pip.
	if fw != nil && !fw.RunsOn(req.PythonVersion) {
		return "python_version_too_old", fw.Name + " needs Python " + fw.PythonMin + " or newer", nil
	}
	if req.AppType != "wsgi" && req.AppType != "asgi" {
		return "invalid_app_type", "", nil
	}
	if !entrypointRe.MatchString(req.Entrypoint) {
		return "invalid_entrypoint", "expected module:callable", nil
	}
	return "", "", nil
}

// normalizeNodeCreate fills a runtime node create's defaults and checks it:
// Node.js 22 (kept in python_version), app type node (a script) or npm (a
// package.json script, "start" by default). The framework catalog is Python's.
func normalizeNodeCreate(req *createPythonAppRequest) (code, detail string) {
	if req.Framework != "" {
		return "invalid_framework", "the framework catalog has Python apps only"
	}
	if req.NodeVersion == "" {
		req.NodeVersion = nodeAppVersion
	}
	if !nodeversions.Allowed(req.NodeVersion) {
		return "invalid_node_version", nodeversions.Describe(nodeversions.ErrNotAllowed, nil)
	}
	req.PythonVersion = req.NodeVersion
	switch req.AppType {
	case "", "node":
		req.AppType = "node"
		if !nodeEntrypointRe.MatchString(req.Entrypoint) {
			return "invalid_entrypoint", "expected a .js, .mjs or .cjs file under the app directory, like server.js"
		}
	case "npm":
		if req.Entrypoint == "" {
			req.Entrypoint = "start"
		}
		if !npmScriptRe.MatchString(req.Entrypoint) {
			return "invalid_entrypoint", "expected the name of a package.json script, like start"
		}
	default:
		return "invalid_app_type", "app_type must be node or npm"
	}
	return "", ""
}

// reservedNodeEnv rejects PORT and HOST in a Node.js app's environment: the
// panel sets them to the app's loopback port.
func reservedNodeEnv(runtime string, env map[string]string) string {
	if runtime != appRuntimeNode {
		return ""
	}
	for k := range env {
		if k == "PORT" || k == "HOST" {
			return "reserved_env"
		}
	}
	return ""
}

// createApp does the owner, quota and port work of a create and stores the
// app. Python and Node.js apps share the package's app quota.
func (h *pythonAppHandler) createApp(c *gin.Context, claims *auth.AccessClaims, req *createPythonAppRequest, fw *pyframeworks.Entry) {
	ctx := c.Request.Context()
	domain, err := h.cfg.Domains.FindByID(ctx, req.DomainID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		return
	}
	if !authz.CanActOnResource(authz.FromClaims(claims), domain.UserID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		return
	}

	if err := containops.CheckSiteOnline(ctx, h.cfg.Containments, domain.UserID); err != nil {
		if containRefusalIsContained(ctx, domain.UserID, err) {
			c.JSON(http.StatusConflict, gin.H{"error": "account_contained", "detail": err.Error()})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		}
		return
	}

	// Resolve app_root under the OWNER's home. The "App directory" field is
	// documented as a path under your home, so a bare "test" (or a rooted
	// "/test") must land at /home/<user>/test — NOT at the filesystem root,
	// where the tenant venv build failed with "Permission denied: '/test'". A
	// leading slash is treated as home-relative; anything escaping the home is
	// rejected up front instead of dying pending->failed at the venv step.
	if h.cfg.Users == nil && (req.StaticRoot != "" || req.MediaRoot != "") {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "owner_no_username"})
		return
	}
	if h.cfg.Users != nil {
		owner, oerr := h.cfg.Users.FindByID(ctx, domain.UserID)
		if oerr != nil || owner == nil || owner.Username == nil || *owner.Username == "" {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "owner_no_username"})
			return
		}
		home := "/home/" + *owner.Username
		in := strings.TrimSpace(req.AppRoot)
		if in == home || strings.HasPrefix(in, home+"/") {
			req.AppRoot = filepath.Clean(in) // already an absolute path under home
		} else {
			// bare "test" or rooted "/test" -> treat as home-relative
			req.AppRoot = filepath.Join(home, strings.TrimPrefix(in, "/"))
		}
		if !models.PathUnder(req.AppRoot, home) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "app_root_outside_home", "detail": "app directory must be under your home"})
			return
		}

		// The app directory is later written into the vhost as an alias target
		// (static/media split), so it must not carry nginx syntax.
		if err := nginxrules.ValidAliasTarget(req.AppRoot + "/"); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_app_root", "detail": invalidAppRootDetail})
			return
		}
	}

	// Package entitlement + per-user quota (Gitea #491). Mirrors the tenant
	// Docker path: gate only when the user has a package (no package = no
	// quota gate, same as docker). Admins bypass.
	if !authz.CanManageServer(authz.FromClaims(claims)) && h.cfg.Users != nil && h.cfg.Packages != nil {
		user, uerr := h.cfg.Users.FindByID(ctx, claims.UserID)
		if uerr != nil || user == nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "user_lookup_failed"})
			return
		}
		if user.PackageID != nil {
			pkg, perr := h.cfg.Packages.FindByID(ctx, *user.PackageID)
			if perr != nil || pkg == nil {
				c.JSON(http.StatusForbidden, gin.H{"error": "no_package"})
				return
			}
			if pkg.MaxPythonApps == 0 {
				detail := "your hosting package does not include Python apps"
				if req.Runtime == appRuntimeNode {
					detail = "your hosting package does not include Node.js apps"
				}
				c.JSON(http.StatusForbidden, gin.H{"error": "python_apps_not_in_package", "detail": detail})
				return
			}
			existing, lerr := h.cfg.Apps.ListByUser(ctx, claims.UserID)
			if lerr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "quota_check_failed"})
				return
			}
			if int64(len(existing)) >= int64(pkg.MaxPythonApps) {
				detail := "Python app limit reached for your hosting package"
				if req.Runtime == appRuntimeNode {
					detail = "app limit reached for your hosting package (Python and Node.js apps count together)"
				}
				c.JSON(http.StatusForbidden, gin.H{"error": "quota_exceeded", "detail": detail})
				return
			}
		}
	}

	port, err := h.cfg.Apps.FindFreeLoopbackPort(ctx)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "no_free_port"})
		return
	}

	app := &models.PythonApp{
		ID:            ulid.Make().String(),
		UserID:        domain.UserID,
		DomainID:      domain.ID,
		Name:          req.Name,
		Runtime:       req.Runtime,
		PythonVersion: req.PythonVersion,
		AppRoot:       req.AppRoot,
		AppType:       req.AppType,
		Entrypoint:    req.Entrypoint,
		BaseURI:       req.BaseURI,
		StaticURL:     req.StaticURL,
		StaticRoot:    req.StaticRoot,
		MediaURL:      req.MediaURL,
		MediaRoot:     req.MediaRoot,
		LoopbackPort:  &port,
		Framework:     req.Framework,
		Status:        models.PythonAppStatusPending,
	}
	if err := h.cfg.Apps.Create(ctx, app); err != nil {
		if isConflict(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "mount_in_use", "detail": "another app already owns this domain + path"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if len(req.Env) > 0 {
		_ = h.cfg.Apps.ReplaceEnv(ctx, app.ID, envMapToRows(req.Env))
	}

	// Attach the nginx proxy (+ static_alias when a split is set) to the domain.
	h.attachProxyRule(ctx, domain, app)
	if h.cfg.Reconciler != nil {
		h.cfg.Reconciler.Schedule(domain.ID)
	}
	c.JSON(http.StatusCreated, gin.H{"app": app})
}

func (h *pythonAppHandler) delete(c *gin.Context) {
	app, ok := h.loadOwned(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	// GH #2289: the row goes first. The reconciler applies every app that has
	// a row, so with the row still there an apply could write back the unit
	// the remove just took down, and then the row went: the deleted app kept
	// running on its port with nothing left to remove it.
	if err := h.cfg.Apps.Delete(ctx, app.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if h.cfg.Agent != nil {
		if _, err := h.cfg.Agent.Call(ctx, "app.python.remove", map[string]any{"app_id": app.ID}); err != nil {
			// The reconciler's sweep removes a unit with no app row.
			slog.WarnContext(ctx, "python app: removing the unit failed — the reconciler removes it later", "app_id", app.ID, "err", err)
		}
	}
	// Detach the proxy rule from the domain.
	if domain, err := h.cfg.Domains.FindByID(ctx, app.DomainID); err == nil {
		h.detachProxyRule(ctx, domain, app)
		if h.cfg.Reconciler != nil {
			h.cfg.Reconciler.Schedule(domain.ID)
		}
	}
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}

func (h *pythonAppHandler) control(c *gin.Context) {
	app, ok := h.loadOwned(c)
	if !ok {
		return
	}
	var req struct {
		Action string `json:"action" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if !pythonAppControlActions[req.Action] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_action", "detail": "action must be start, stop, restart or rebuild"})
		return
	}
	// A suspended account's apps stay stopped until the suspension is lifted.
	if req.Action != "stop" && h.ownerSuspended(c.Request.Context(), app.UserID) {
		c.JSON(http.StatusConflict, gin.H{"error": "account_suspended", "detail": "the account is suspended: its apps stay stopped until the suspension is lifted"})
		return
	}
	if req.Action != "stop" {
		if err := containops.CheckAppStart(c.Request.Context(), h.cfg.Containments, app); err != nil {
			if containRefusalIsContained(c.Request.Context(), app.UserID, err) {
				c.JSON(http.StatusConflict, gin.H{"error": "account_contained", "detail": err.Error()})
			} else {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			}
			return
		}
	}
	raw, err := h.cfg.Agent.Call(c.Request.Context(), "app.python.control", map[string]any{"app_id": app.ID, "action": req.Action})
	if err != nil {
		// A rebuild while a build runs is refused until it ends (the running
		// build would record its result and undo the rebuild): a 409 a deploy
		// script can retry on, not a failure.
		var ae *agentwire.AgentError
		if req.Action == "rebuild" && errors.As(err, &ae) && ae.Code == agent.CodeFailedPrecondition {
			c.JSON(http.StatusConflict, gin.H{"error": "build_running", "detail": "a build of this app is already running; rebuild it once that build has finished"})
			return
		}
		respondAgentError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json", raw)
}

// ownerSuspended reports whether the app's owner is suspended.
func (h *pythonAppHandler) ownerSuspended(ctx context.Context, userID string) bool {
	if h.cfg.Users == nil {
		return false
	}
	u, err := h.cfg.Users.FindByID(ctx, userID)
	return err == nil && u != nil && u.Suspended
}

// pythonAppControlActions are the controls an app owner may send. rebuild
// builds the app again (npm ci/install + npm run build, or pip install -r)
// on the next reconcile pass and restarts it when the build is done: an app
// is otherwise built only when its package.json, lockfile or
// requirements.txt change, so new code alone is never built.
var pythonAppControlActions = map[string]bool{"start": true, "stop": true, "restart": true, "rebuild": true}

func (h *pythonAppHandler) logs(c *gin.Context) {
	app, ok := h.loadOwned(c)
	if !ok {
		return
	}
	raw, err := h.cfg.Agent.Call(c.Request.Context(), "app.python.logs", map[string]any{"app_id": app.ID, "lines": 200})
	if err != nil {
		respondAgentError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json", raw)
}

// checkNodeVersion answers for a Node.js major an app can't use and reports
// whether it can: 22 always; another only if allowlisted and installed,
// which the agent is asked (fail closed).
func (h *pythonAppHandler) checkNodeVersion(c *gin.Context, major string) bool {
	err := nodeversions.Check(c.Request.Context(), h.cfg.Agent, major)
	switch {
	case err == nil:
		return true
	case errors.Is(err, nodeversions.ErrNotAllowed):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_node_version", "detail": nodeversions.Describe(err, nil)})
	case errors.Is(err, nodeversions.ErrNotInstalled):
		avail, _ := nodeversions.Installed(c.Request.Context(), h.cfg.Agent)
		c.JSON(http.StatusBadRequest, gin.H{"error": "node_version_not_installed", "detail": nodeversions.Describe(err, avail), "available": avail})
	default:
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "node_versions_unavailable", "detail": nodeversions.Describe(err, nil)})
	}
	return false
}

// nodeVersions lists the Node.js majors an app can run on now.
func (h *pythonAppHandler) nodeVersions(c *gin.Context) {
	// On an agent error this is 22 alone: nothing unverified is offered.
	majors, _ := nodeversions.Installed(c.Request.Context(), h.cfg.Agent)
	type entry struct {
		Major  string `json:"major"`
		Label  string `json:"label"`
		System bool   `json:"system,omitempty"`
	}
	data := make([]entry, 0, len(majors))
	for _, m := range majors {
		e := entry{Major: m, Label: m}
		if m == nodeversions.System {
			e.Label, e.System = m+" (system)", true
		}
		data = append(data, e)
	}
	c.JSON(http.StatusOK, gin.H{"data": data})
}

// putNodeVersion moves a Node.js app to another major. The reconciler
// rebuilds it (the build marker carries the major) and restarts it with
// the new unit.
func (h *pythonAppHandler) putNodeVersion(c *gin.Context) {
	app, ok := h.loadOwned(c)
	if !ok {
		return
	}
	var req struct {
		NodeVersion string `json:"node_version" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if app.Runtime != appRuntimeNode {
		c.JSON(http.StatusBadRequest, gin.H{"error": "not_a_node_app", "detail": "only a Node.js app has a Node.js version"})
		return
	}
	if app.Status == models.PythonAppStatusBuilding {
		c.JSON(http.StatusConflict, gin.H{"error": "build_running", "detail": "a build of this app is running; change its Node.js version once it has finished"})
		return
	}
	if !h.checkNodeVersion(c, req.NodeVersion) {
		return
	}
	if req.NodeVersion != app.PythonVersion {
		if err := h.cfg.Apps.SetPythonVersion(c.Request.Context(), app.ID, req.NodeVersion); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		if h.cfg.Reconciler != nil {
			h.cfg.Reconciler.Schedule(app.DomainID)
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "node_version": req.NodeVersion})
}

func (h *pythonAppHandler) putEnv(c *gin.Context) {
	app, ok := h.loadOwned(c)
	if !ok {
		return
	}
	var req struct {
		Env map[string]string `json:"env"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if code := reservedNodeEnv(app.Runtime, req.Env); code != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": code, "detail": "PORT and HOST are set by the panel for a Node.js app"})
		return
	}
	if err := h.cfg.Apps.ReplaceEnv(c.Request.Context(), app.ID, envMapToRows(req.Env)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if h.cfg.Reconciler != nil {
		h.cfg.Reconciler.Schedule(app.DomainID)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// putStatic sets or clears the static-asset split on an existing app
// (GH #878) — the Passenger public/ equivalent for hand-configured apps.
// Both fields empty clears the mapping; nginx goes back to proxying
// everything to the app.
func (h *pythonAppHandler) putStatic(c *gin.Context) {
	app, ok := h.loadOwned(c)
	if !ok {
		return
	}
	var req struct {
		StaticURL  string `json:"static_url"`
		StaticRoot string `json:"static_root"`
		MediaURL   string `json:"media_url"`
		MediaRoot  string `json:"media_root"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if err := validateStaticSplit(req.StaticURL, req.StaticRoot); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_static", "detail": err.Error()})
		return
	}
	if err := validateMediaSplit(req.MediaURL, req.MediaRoot); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_media", "detail": err.Error()})
		return
	}
	ctx := c.Request.Context()
	domain, err := h.cfg.Domains.FindByID(ctx, app.DomainID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		return
	}
	for _, split := range [][2]string{{req.StaticURL, req.StaticRoot}, {req.MediaURL, req.MediaRoot}} {
		if split[0] != "" && split[1] != "" && nginxrules.ValidAliasTarget(aliasTargetFor(app, split[1])) != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_app_root", "detail": invalidAppRootDetail})
			return
		}
	}
	// A stored app root may predate the domain's current home.
	if req.StaticRoot != "" || req.MediaRoot != "" {
		if h.cfg.Users == nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "owner_no_username"})
			return
		}
		owner, err := h.cfg.Users.FindByID(ctx, domain.UserID)
		if err != nil || owner == nil || owner.Username == nil || *owner.Username == "" {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "owner_no_username"})
			return
		}
		// The app folder may be the home itself: its aliases are always "<folder>/<split>/", inside with a slash.
		if !owner.IsAdmin && !models.PathUnder(app.AppRoot, "/home/"+*owner.Username) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "app_root_outside_home", "detail": "app directory must be under your home"})
			return
		}
	}
	app.StaticURL, app.StaticRoot = req.StaticURL, req.StaticRoot
	app.MediaURL, app.MediaRoot = req.MediaURL, req.MediaRoot
	if err := h.cfg.Apps.Update(ctx, app); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	// Re-attach: drop any previous static_alias for this app (its location
	// may have changed), then upsert the new mapping. attachProxyRule
	// persists the domain.
	dropStaticRules(domain, app)
	h.attachProxyRule(ctx, domain, app)
	if h.cfg.Reconciler != nil {
		h.cfg.Reconciler.Schedule(app.DomainID)
	}
	c.JSON(http.StatusOK, gin.H{"app": app})
}

// attachProxyRule appends a proxy_pass nginx rule (base_uri -> loopback port)
// to the domain so the existing reconciler renders the vhost.
func (h *pythonAppHandler) attachProxyRule(ctx context.Context, domain *models.Domain, app *models.PythonApp) {
	rules := append(models.NginxRules{}, domain.NginxRules...)
	upsert := func(rule models.NginxRule) {
		for i := range rules {
			if rules[i].Type == rule.Type && rules[i].Path == rule.Path {
				rules[i] = rule
				return
			}
		}
		rules = append(rules, rule)
	}
	upsertAlias := func(typ, loc, alias string) {
		if err := nginxrules.ValidAliasTarget(alias); err != nil {
			slog.Error("python apps: alias rule not attached", "domain", domain.Name, "type", typ, "reason", err.Error())
			return
		}
		upsert(models.NginxRule{Type: typ, Path: loc, Target: alias})
	}
	ws := true
	upsert(models.NginxRule{Type: "proxy_pass", Path: app.BaseURI, Target: proxyTargetFor(app), Websocket: &ws})
	// Static split (GH #878): serve <base><static_url> from
	// <app_root>/<static_root>. Django prefixes STATIC_URL with SCRIPT_NAME
	// (=base_uri), so the location is base_uri + static_url.
	if app.StaticURL != "" && app.StaticRoot != "" {
		loc := strings.TrimSuffix(app.BaseURI, "/") + app.StaticURL
		upsertAlias("static_alias", loc, aliasTargetFor(app, app.StaticRoot))
	}
	// Media split (GH #878): same, but rendered as media_alias (short cache —
	// user uploads can change at a URL, unlike immutable static assets).
	if app.MediaURL != "" && app.MediaRoot != "" {
		loc := strings.TrimSuffix(app.BaseURI, "/") + app.MediaURL
		upsertAlias("media_alias", loc, aliasTargetFor(app, app.MediaRoot))
	}
	domain.NginxRules = rules
	_ = h.cfg.Domains.Update(ctx, domain)
}

const invalidAppRootDetail = "app directory may not contain spaces, quotes, $, #, \\, ; or braces"

// aliasTargetFor is the nginx alias target for one of the app's static or
// media roots.
func aliasTargetFor(app *models.PythonApp, root string) string {
	return strings.TrimSuffix(app.AppRoot, "/") + "/" + strings.Trim(root, "/") + "/"
}

// dropStaticRules removes (in memory) every static_alias rule pointing into
// this app's tree, so a changed or cleared split doesn't leave the old
// location behind. The caller persists via attachProxyRule / Domains.Update.
func dropStaticRules(domain *models.Domain, app *models.PythonApp) {
	var kept models.NginxRules
	for _, r := range domain.NginxRules {
		if models.IsAliasRule(r.Type) && app.AppRoot != "" && models.PathUnder(r.Target, app.AppRoot) {
			continue
		}
		kept = append(kept, r)
	}
	domain.NginxRules = kept
}

// frameworkDTO is the catalog projection the UI needs — no template bytes, and
// snake_case keys consistent with the rest of the API.
type frameworkDTO struct {
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	Docs        string   `json:"docs,omitempty"`
	AppType     string   `json:"app_type"`
	Server      string   `json:"server"`
	PythonMin   string   `json:"python_min,omitempty"`
	NeedsDB     string   `json:"needs_db,omitempty"`
}

// frameworks lists the JAB-164 marketplace entries for the Catalog tab.
func (h *pythonAppHandler) frameworks(c *gin.Context) {
	out := []frameworkDTO{}
	if h.cfg.Catalog != nil {
		for _, e := range h.cfg.Catalog.All() {
			out = append(out, frameworkDTO{
				Slug: e.Slug, Name: e.Name, Version: e.Version, Description: e.Description,
				Tags: e.Tags, Icon: e.Icon, Docs: e.Docs, AppType: e.AppType,
				Server: e.Server, PythonMin: e.PythonMin, NeedsDB: e.NeedsDB,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"frameworks": out})
}

func (h *pythonAppHandler) detachProxyRule(ctx context.Context, domain *models.Domain, app *models.PythonApp) {
	domain.NginxRules = domain.NginxRules.WithoutPythonApp(app)
	_ = h.cfg.Domains.Update(ctx, domain)
}

func proxyTargetFor(app *models.PythonApp) string {
	return app.ProxyTarget()
}

func envMapToRows(m map[string]string) []models.PythonAppEnv {
	rows := make([]models.PythonAppEnv, 0, len(m))
	for k, v := range m {
		rows = append(rows, models.PythonAppEnv{ID: ulid.Make().String(), Key: k, Value: v})
	}
	return rows
}

// versions lists the Python interpreters installed on this host so the UI
// only ever offers a version that will actually build (GH #357).
func (h *pythonAppHandler) versions(c *gin.Context) {
	if h.cfg.Agent == nil {
		c.JSON(http.StatusOK, gin.H{"versions": []string{}, "default": ""})
		return
	}
	raw, err := h.cfg.Agent.Call(c.Request.Context(), "app.python.versions", nil)
	if err != nil {
		respondAgentError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json", raw)
}

// installedPythonVersions asks the agent which python3.X interpreters exist.
// Fail-open: on any agent/probe error the caller skips the create-time gate
// rather than blocking creation when the probe is unavailable.
func (h *pythonAppHandler) installedPythonVersions(ctx context.Context) ([]string, error) {
	if h.cfg.Agent == nil {
		return nil, nil
	}
	raw, err := h.cfg.Agent.Call(ctx, "app.python.versions", nil)
	if err != nil {
		return nil, err
	}
	var res struct {
		Versions []string `json:"versions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return res.Versions, nil
}

func containsStr(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
