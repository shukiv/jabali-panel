// Python and Node.js app create + env management from the CLI (Gitea #548,
// ADR-0175). Mirrors the create + putEnv contracts in api/python_apps.go: same
// validation (runtime, version / app type / entrypoint / base URI), the same
// free-loopback-port allocation, owner = the domain's owner, and the same
// proxy_pass nginx rule attached to the domain so the reconciler renders the
// vhost. Created apps are identical rows to GUI installs, so
// list/start/stop/restart/logs/delete work on them unchanged.
package main

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nginxrules"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nodeversions"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/pyframeworks"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// loadPyFrameworkCatalogCLI loads the JAB-164 framework catalog with the same
// deployed-path + dev-fallback used by the server.
func loadPyFrameworkCatalogCLI() *pyframeworks.Catalog {
	cat, _ := pyframeworks.LoadDir("/usr/local/share/jabali/py-frameworks")
	if cat.Len() == 0 {
		if c2, _ := pyframeworks.LoadDir("install/py-frameworks"); c2.Len() > 0 {
			return c2
		}
	}
	return cat
}

// Validation regexes mirror api/python_apps.go.
var (
	cliPyVersionRe  = regexp.MustCompile(`^3\.(?:[0-9]|1[0-9])$`)
	cliEntrypointRe = regexp.MustCompile(`^[A-Za-z0-9_.]+:[A-Za-z0-9_]+$`)
	// Node.js apps (ADR-0175).
	cliNodeEntrypointRe = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*\.(js|mjs|cjs)$`)
	cliNpmScriptRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.-]{0,63}$`)
)

// cliNodeVersion is the Node.js major an app gets when it names none: the
// system's (ADR-0175). An installed major is allowed too (ADR-0182).
const cliNodeVersion = nodeversions.System

// cliNodeCreate fills and checks a --runtime node create, as the API's
// normalizeNodeCreate does: an allowlisted Node.js major (installed: the
// caller checks with the agent), app type node (a script, the default)
// or npm (a package.json script, "start" by default), no framework.
func cliNodeCreate(appType, entry *string, nodeVersion, framework string, appTypeSet bool) error {
	if framework != "" {
		return fmt.Errorf("--framework is for Python apps only")
	}
	if !nodeversions.Allowed(nodeVersion) {
		return fmt.Errorf("invalid --node-version %q (%s)", nodeVersion, nodeversions.Describe(nodeversions.ErrNotAllowed, nil))
	}
	if !appTypeSet {
		*appType = "node"
	}
	switch *appType {
	case "node":
		if !cliNodeEntrypointRe.MatchString(*entry) {
			return fmt.Errorf("invalid --entrypoint %q (a .js, .mjs or .cjs file under the app root, like server.js)", *entry)
		}
	case "npm":
		if *entry == "" {
			*entry = "start"
		}
		if !cliNpmScriptRe.MatchString(*entry) {
			return fmt.Errorf("invalid --entrypoint %q (the name of a package.json script, like start)", *entry)
		}
	default:
		return fmt.Errorf("invalid --app-type %q (node|npm)", *appType)
	}
	return nil
}

// cliReservedNodeEnv refuses PORT and HOST for a Node.js app: the panel sets
// them to the app's loopback port.
func cliReservedNodeEnv(runtime string, keys []string) error {
	if runtime != "node" {
		return nil
	}
	for _, k := range keys {
		if k == "PORT" || k == "HOST" {
			return fmt.Errorf("%s is set by the panel for a Node.js app", k)
		}
	}
	return nil
}

func newPythonAppCreateCmd() *cobra.Command {
	var (
		name        string
		domainID    string
		domain      string
		runtime     string
		nodeVersion string
		pyVersion   string
		appType     string
		entry       string
		appRoot     string
		baseURI     string
		envPairs    []string
		framework   string
	)
	// Framework-derived static split (Django STATIC_ROOT), attached as an nginx
	// static_alias rule alongside the proxy_pass so /static/ is served from disk.
	var fwStaticURL, fwStaticRoot string
	cmd := &cobra.Command{
		Use:     "create",
		Short:   "Create a Python or Node.js app (same validation + port/proxy allocation as the UI)",
		Args:    cobra.NoArgs,
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name == "" {
				return fmt.Errorf("--name is required")
			}
			if baseURI == "" {
				baseURI = "/"
			}
			if err := api.ValidAppBaseURI(baseURI); err != nil {
				return fmt.Errorf("invalid --base-uri %q: %w", baseURI, err)
			}
			switch runtime {
			case "python":
			case "node":
				if err := cliNodeCreate(&appType, &entry, nodeVersion, framework, cmd.Flags().Changed("app-type")); err != nil {
					return err
				}
				if err := cliCheckNodeVersion(nodeVersion); err != nil {
					return err
				}
				pyVersion = nodeVersion // python_version holds a Node.js app's major
			default:
				return fmt.Errorf("invalid --runtime %q (python|node)", runtime)
			}
			envKeys := make([]string, 0, len(envPairs))
			for _, kv := range envPairs {
				k, _, _ := strings.Cut(kv, "=")
				envKeys = append(envKeys, k)
			}
			if err := cliReservedNodeEnv(runtime, envKeys); err != nil {
				return err
			}
			// JAB-164: a framework install derives app_type/entrypoint (and a
			// default python version) from the catalog entry; the reconciler then
			// scaffolds the starter + deps + generated secrets before first apply.
			var fw *pyframeworks.Entry
			if framework != "" {
				fe, ok := loadPyFrameworkCatalogCLI().Get(framework)
				if !ok {
					return fmt.Errorf("unknown --framework %q (run `python-app frameworks` to list)", framework)
				}
				fw = &fe
				spec, serr := fe.ResolveCreate()
				if serr != nil {
					return fmt.Errorf("resolve framework %q: %w", framework, serr)
				}
				appType = spec.AppType
				entry = spec.Entrypoint
				fwStaticURL, fwStaticRoot = spec.StaticURL, spec.StaticRoot
				// Do NOT default to fe.PythonMin: that is the framework's *minimum*,
				// not a version guaranteed installed on this host (GH#357 scar —
				// never provision against an uninstalled runtime). The CLI has no
				// agent handle to probe installed versions, so require an explicit
				// --python-version and let the validation below enforce it.
			}
			if appType == "" {
				appType = "wsgi"
			}
			if runtime == "python" {
				if !cliPyVersionRe.MatchString(pyVersion) {
					return fmt.Errorf("invalid --python-version %q (e.g. 3.11, 3.12)", pyVersion)
				}
				// GH #2156: same python_min gate as the API.
				if fw != nil && !fw.RunsOn(pyVersion) {
					return fmt.Errorf("--framework %s needs Python %s or newer (got --python-version %s)", framework, fw.PythonMin, pyVersion)
				}
				if appType != "wsgi" && appType != "asgi" {
					return fmt.Errorf("invalid --app-type %q (wsgi|asgi)", appType)
				}
				if !cliEntrypointRe.MatchString(entry) {
					return fmt.Errorf("invalid --entrypoint %q (expected module:callable)", entry)
				}
			}
			if appRoot == "" {
				return fmt.Errorf("--app-root is required")
			}
			if domainID == "" && domain == "" {
				return fmt.Errorf("one of --domain-id or --domain is required")
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			domRepo := domainRepoFromDB()
			var dom *models.Domain
			var derr error
			if domainID != "" {
				dom, derr = domRepo.FindByID(ctx, domainID)
			} else {
				dom, derr = domRepo.FindByName(ctx, domain)
			}
			if derr != nil || dom == nil {
				return fmt.Errorf("domain not found (check --domain/--domain-id)")
			}

			// Resolve --app-root under the owner's home so a bare "test" (or a
			// rooted "/test") lands at /home/<user>/test, not at the filesystem
			// root where the tenant venv build fails "Permission denied".
			owner, uerr := repository.NewUserRepository(sharedDB).FindByID(ctx, dom.UserID)
			if uerr != nil || owner == nil || owner.Username == nil || *owner.Username == "" {
				return fmt.Errorf("domain owner has no linux username")
			}
			home := "/home/" + *owner.Username
			in := strings.TrimSpace(appRoot)
			if in == home || strings.HasPrefix(in, home+"/") {
				appRoot = filepath.Clean(in) // already an absolute path under home
			} else {
				appRoot = filepath.Join(home, strings.TrimPrefix(in, "/"))
			}
			if appRoot != home && !strings.HasPrefix(appRoot, home+"/") {
				return fmt.Errorf("--app-root must be under the owner's home (%s)", home)
			}
			if err := validateCLIAppRoot(appRoot); err != nil {
				return err
			}

			repo := pythonAppRepoFromDB()
			port, err := repo.FindFreeLoopbackPort(ctx)
			if err != nil {
				return fmt.Errorf("allocate loopback port: %w", err)
			}
			if err := containops.CheckSiteOnline(ctx, repository.NewAccountContainmentRepository(sharedDB), dom.UserID); err != nil {
				return fmt.Errorf("domain %s: %w", dom.Name, err)
			}
			app := &models.PythonApp{
				ID:            ulid.Make().String(),
				UserID:        dom.UserID,
				DomainID:      dom.ID,
				Name:          name,
				Runtime:       runtime,
				PythonVersion: pyVersion,
				AppRoot:       appRoot,
				AppType:       appType,
				Entrypoint:    entry,
				BaseURI:       baseURI,
				LoopbackPort:  &port,
				Framework:     framework,
				Status:        models.PythonAppStatusPending,
			}
			if err := repo.Create(ctx, app); err != nil {
				return fmt.Errorf("create app (domain+path may already be in use): %w", err)
			}
			// JAB-343: app, env, and domain rules must not partially succeed
			// silently. A failure after the app row is inserted rolls the app
			// back (Delete) and returns the error, so the operator sees the
			// failure instead of a half-created pending app whose env is missing
			// or that has no proxy rule (and is therefore unreachable). The env
			// rows are removed with the app (the parse-error path above uses the
			// same Delete compensation).
			if len(envPairs) > 0 {
				rows, perr := parsePythonEnvPairs(envPairs)
				if perr != nil {
					_ = repo.Delete(ctx, app.ID)
					return perr
				}
				if err := repo.ReplaceEnv(ctx, app.ID, rows); err != nil {
					_ = repo.Delete(ctx, app.ID)
					return fmt.Errorf("persist app env: %w", err)
				}
			}
			if err := attachPythonProxyRuleCLI(ctx, dom, app, fwStaticURL, fwStaticRoot); err != nil {
				_ = repo.Delete(ctx, app.ID)
				return fmt.Errorf("attach proxy/static rules: %w", err)
			}

			cliAuditOK(ctx, "python_app.create", "python_app", app.ID, &dom.UserID)
			if jsonOutput {
				return printJSON(app)
			}
			kind := "Python"
			if runtime == "node" {
				kind = "Node.js"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created %s app %s (%s) on %s%s → 127.0.0.1:%d (status=pending; the reconciler will provision it).\n",
				kind, app.Name, app.ID, dom.Name, baseURI, port)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "app name (required)")
	cmd.Flags().StringVar(&domainID, "domain-id", "", "domain id to mount on (or use --domain)")
	cmd.Flags().StringVar(&domain, "domain", "", "domain name to mount on (resolved to its id)")
	cmd.Flags().StringVar(&runtime, "runtime", "python", "python|node")
	cmd.Flags().StringVar(&pyVersion, "python-version", "", "Python version, e.g. 3.12 (required for --runtime python)")
	cmd.Flags().StringVar(&nodeVersion, "node-version", cliNodeVersion, "Node.js major for --runtime node: "+cliNodeVersion+" (the system's) or an installed one (jabali node version list)")
	cmd.Flags().StringVar(&appType, "app-type", "wsgi", "wsgi|asgi; for --runtime node: node (default) or npm")
	cmd.Flags().StringVar(&entry, "entrypoint", "", "module:callable, e.g. myapp.wsgi:application (required unless --framework); for --runtime node: a script like server.js, or with --app-type npm a package.json script (default start)")
	cmd.Flags().StringVar(&framework, "framework", "", "marketplace slug (e.g. django, flask, fastapi); derives app-type/entrypoint and scaffolds the starter")
	cmd.Flags().StringVar(&appRoot, "app-root", "", "app root under the owner's home, e.g. domains/example.com/app (required; the home itself is not writable)")
	cmd.Flags().StringVar(&baseURI, "base-uri", "/", "URL path on the domain where the app answers; not a folder")
	cmd.Flags().StringArrayVar(&envPairs, "env", nil, "KEY=VALUE (repeatable)")
	return cmd
}

func parsePythonEnvPairs(pairs []string) ([]models.PythonAppEnv, error) {
	rows := make([]models.PythonAppEnv, 0, len(pairs))
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--env %q must be KEY=VALUE", kv)
		}
		rows = append(rows, models.PythonAppEnv{ID: ulid.Make().String(), Key: k, Value: v})
	}
	return rows, nil
}

// validateCLIAppRoot refuses an app directory that could not be written into
// the vhost as an alias target.
func validateCLIAppRoot(appRoot string) error {
	if err := nginxrules.ValidAliasTarget(appRoot + "/"); err != nil {
		return fmt.Errorf("--app-root may not contain spaces, quotes, $, #, \\, ; or braces")
	}
	return nil
}

// attachPythonProxyRuleCLI mirrors api.attachProxyRule: proxy_pass base_uri ->
// loopback port, replacing any same-path rule, then persists the domain so the
// reconciler renders the vhost.
func attachPythonProxyRuleCLI(ctx context.Context, dom *models.Domain, app *models.PythonApp, staticURL, staticRoot string) error {
	port := 0
	if app.LoopbackPort != nil {
		port = *app.LoopbackPort
	}
	ws := true
	rules := append(models.NginxRules{}, dom.NginxRules...)

	upsert := func(rule models.NginxRule) {
		for i := range rules {
			if rules[i].Type == rule.Type && rules[i].Path == rule.Path {
				rules[i] = rule
				return
			}
		}
		rules = append(rules, rule)
	}

	upsert(models.NginxRule{Type: "proxy_pass", Path: app.BaseURI, Target: "http://127.0.0.1:" + strconv.Itoa(port), Websocket: &ws})

	// Framework static split (Django STATIC_ROOT): serve <base><static_url> from
	// <app_root>/<static_root> so admin/site static loads without hitting gunicorn.
	// Django prefixes STATIC_URL with SCRIPT_NAME (=base_uri), so the location is
	// base_uri + static_url; matches what the app requests.
	if staticURL != "" && staticRoot != "" {
		loc := strings.TrimSuffix(app.BaseURI, "/") + staticURL
		alias := strings.TrimSuffix(app.AppRoot, "/") + "/" + strings.Trim(staticRoot, "/") + "/"
		if err := nginxrules.ValidAliasTarget(alias); err != nil {
			return fmt.Errorf("static alias not attached: %w", err)
		}
		upsert(models.NginxRule{Type: "static_alias", Path: loc, Target: alias})
	}

	dom.NginxRules = rules
	return domainRepoFromDB().Update(ctx, dom)
}

// detachPythonRulesCLI removes the app's proxy_pass + framework static_alias
// rules from its domain on delete (mirrors the API handler's detach; the CLI
// delete previously left them orphaned on the domain vhost).
func detachPythonRulesCLI(ctx context.Context, app *models.PythonApp) {
	if app.DomainID == "" {
		return
	}
	dom, err := domainRepoFromDB().FindByID(ctx, app.DomainID)
	if err != nil || dom == nil {
		return
	}
	target := "http://127.0.0.1:"
	if app.LoopbackPort != nil {
		target += strconv.Itoa(*app.LoopbackPort)
	}
	aliasPrefix := strings.TrimSuffix(app.AppRoot, "/") + "/"
	var kept models.NginxRules
	for _, r := range dom.NginxRules {
		if r.Type == "proxy_pass" && r.Path == app.BaseURI && r.Target == target {
			continue
		}
		if r.Type == "static_alias" && app.AppRoot != "" && strings.HasPrefix(r.Target, aliasPrefix) {
			continue
		}
		kept = append(kept, r)
	}
	dom.NginxRules = kept
	_ = domainRepoFromDB().Update(ctx, dom)
}

func newPythonAppEnvCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "env",
		Short: "View or update a Python app's environment variables",
	}
	cmd.AddCommand(newPythonAppEnvGetCmd(), newPythonAppEnvSetCmd())
	return cmd
}

func newPythonAppEnvGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <app-id>",
		Short:   "List the app's environment variables (values are not masked — python_app_env has no secret flag)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			rows, err := pythonAppRepoFromDB().ListEnv(ctx, args[0])
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(rows)
			}
			for _, r := range rows {
				fmt.Fprintf(cmd.OutOrStdout(), "%s=%s\n", r.Key, r.Value)
			}
			return nil
		},
	}
}

func newPythonAppEnvSetCmd() *cobra.Command {
	var replace bool
	cmd := &cobra.Command{
		Use:     "set <app-id> <KEY=VALUE> [<KEY=VALUE>...]",
		Short:   "Set env vars (merge by default; --replace swaps the whole set)",
		Args:    cobra.MinimumNArgs(2),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			repo := pythonAppRepoFromDB()
			app, err := repo.FindByID(ctx, args[0])
			if err != nil {
				return fmt.Errorf("app not found: %w", err)
			}
			keys := make([]string, 0, len(args)-1)
			for _, kv := range args[1:] {
				k, _, _ := strings.Cut(kv, "=")
				keys = append(keys, k)
			}
			if err := cliReservedNodeEnv(app.Runtime, keys); err != nil {
				return err
			}
			merged := map[string]string{}
			if !replace {
				existing, lerr := repo.ListEnv(ctx, app.ID)
				if lerr != nil {
					return lerr
				}
				for _, r := range existing {
					merged[r.Key] = r.Value
				}
			}
			for _, kv := range args[1:] {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return fmt.Errorf("argument %q is not KEY=VALUE", kv)
				}
				merged[k] = v
			}
			rows := make([]models.PythonAppEnv, 0, len(merged))
			for k, v := range merged {
				rows = append(rows, models.PythonAppEnv{ID: ulid.Make().String(), Key: k, Value: v})
			}
			if err := repo.ReplaceEnv(ctx, app.ID, rows); err != nil {
				return fmt.Errorf("replace env: %w", err)
			}
			cliAuditOK(ctx, "python_app.env_update", "python_app", app.ID, &app.UserID)
			fmt.Fprintf(cmd.OutOrStdout(), "Updated env for %s (%d vars). Restart the app to apply.\n", app.Name, len(rows))
			return nil
		},
	}
	cmd.Flags().BoolVar(&replace, "replace", false, "replace the entire env set instead of merging")
	return cmd
}
