package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// invoiceshelf_install.go — installs InvoiceShelf (GH #631), a Laravel
// invoicing app (maintained Crater fork), on the per-user PHP-FPM pool.
//
// Two things make this the "hard" catalog entry vs the flat-file apps:
//
//  1. Laravel serves from public/, but jabali's docroot is fixed. Rather
//     than an alias/symlink dance (fragile under FPM + open_basedir), we
//     FLATTEN: move public/* up to the install root and rewrite the front
//     controller's two "/../" bootstrap paths — the same "no-public-dir"
//     shape Flarum ships prebuilt. The app's sensitive dirs (vendor,
//     storage, config, bootstrap, database, .env, artisan) then sit in the
//     webroot and are denied by a per-install nginx snippet (Flarum-style,
//     using = / ^~ precedence to beat the vhost's `~ \.php$`).
//
//  2. Onboarding is a stateful web wizard. We skip it: the release ships a
//     seeder path (DatabaseSeeder → UsersTableSeeder) that creates a working
//     super-admin + company + roles + default data. We run migrate --seed,
//     then patch the admin's identity to the operator's values and mark
//     Setting profile_complete=COMPLETED so the site opens at /login. This
//     is the app's own creation code, not a re-implementation.
//
// Pinned to the official release zip (vendor/ bundled), SHA-256 verified
// before extract, per the catalog's no-floating-latest bar (GH #631).

const (
	invoiceshelfVersion    = "2.4.2"
	invoiceshelfTarballURL = "https://github.com/InvoiceShelf/InvoiceShelf/releases/download/" + invoiceshelfVersion + "/InvoiceShelf.zip"
	invoiceshelfTarballSHA = "24277665597a013e7467c31cd7634852ab98491cc6b0cf616552c675d1eeace6"
)

type invoiceshelfInstallReq struct {
	AppType      string `json:"app_type"` // present, ignored
	OSUser       string `json:"os_user"`
	Docroot      string `json:"docroot"`
	Subdirectory string `json:"subdirectory"`
	SiteURL      string `json:"site_url"`
	SiteTitle    string `json:"site_title"`
	// Currency is the ISO 4217 company currency (GH #1042). Optional;
	// empty falls back to USD. Validated to ^[A-Z]{3}$ before it goes
	// anywhere near the tinker env.
	Currency string `json:"currency"`
	// Country is the ISO 3166-1 alpha-2 company country (GH #1042
	// follow-up). Optional; empty falls back to US (the wizard's own
	// default). Validated to ^[A-Z]{2}$ like Currency.
	Country    string `json:"country"`
	AdminEmail string `json:"admin_email"`
	AdminPass  string `json:"admin_pass"`
	DBName     string `json:"db_name"`
	DBUser     string `json:"db_user"`
	DBPassword string `json:"db_password"`
	DBHost     string `json:"db_host"`
	UseWWW     bool   `json:"use_www"`
}

type invoiceshelfInstallResp struct {
	Version string `json:"version"`
}

func invoiceshelfInstallHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var req invoiceshelfInstallReq
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	switch {
	case req.OSUser == "":
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "os_user is required"}
	case req.Docroot == "":
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "docroot is required"}
	case req.AdminEmail == "":
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "admin_email is required"}
	case req.AdminPass == "":
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "admin_pass is required"}
	case req.DBName == "" || req.DBUser == "" || req.DBPassword == "":
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "db_name, db_user, db_password are required"}
	}
	// admin_email lands in a tinker one-liner; refuse quotes/CR/LF so it
	// can't break out of the PHP string literal (the agent runs as root).
	if len(req.AdminEmail) > 254 || strings.ContainsAny(req.AdminEmail, "'\"\\\r\n") {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "admin_email contains illegal characters"}
	}
	if req.SiteTitle == "" {
		req.SiteTitle = "InvoiceShelf"
	}
	if req.Currency == "" {
		req.Currency = "USD"
	}
	if !regexp.MustCompile(`^[A-Z]{3}$`).MatchString(req.Currency) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "currency must be a 3-letter ISO 4217 code"}
	}
	if req.Country == "" {
		req.Country = "US"
	}
	if !regexp.MustCompile(`^[A-Z]{2}$`).MatchString(req.Country) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "country must be a 2-letter ISO 3166-1 alpha-2 code"}
	}
	if err := validateDocrootPath(req.OSUser, req.Docroot); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: err.Error()}
	}
	installPath, err := appInstallPath(req.Docroot, req.Subdirectory)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: err.Error()}
	}
	domain, derr := DomainFromSiteURL(req.SiteURL)
	if derr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("derive domain from site_url: %v", derr)}
	}
	if err := checkInvoiceShelfSnippetParams(domain, req.OSUser, req.Subdirectory, installPath); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: err.Error()}
	}
	dbHost := req.DBHost
	if dbHost == "" {
		dbHost = "localhost"
	}

	if req.Subdirectory != "" {
		if out, err := runBoundedOutput(buildSystemdRunCmd(ctx, req.OSUser, "mkdir", "-p", installPath), 0); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("mkdir %s: %v (%s)", installPath, err, truncateStr(string(out), 256))}
		}
	}
	removePlaceholderIndex(ctx, installPath)

	// Download + verify, then extract as the OS user (strip InvoiceShelf/).
	tmpDir, err := stagingMkdirTemp("invoiceshelf-")
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("staging mktemp: %v", err)}
	}
	defer os.RemoveAll(tmpDir)
	zipPath := filepath.Join(tmpDir, "invoiceshelf.zip")
	dlCtx, dlCancel := context.WithTimeout(ctx, 15*time.Minute)
	defer dlCancel()
	if err := invoiceshelfDownload(dlCtx, zipPath); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	if err := os.Chmod(zipPath, 0o644); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("chmod zip: %v", err)}
	}
	// Idempotent reinstall (GH #1042): a prior FAILED install — or an
	// incomplete delete from before the delete list was completed — can leave
	// app artifacts at installPath, and the move-up / flatten `mv` steps then
	// die "cannot overwrite '…': Directory not empty" (johnnyq hit this on
	// `favicons`, then would hit it again on `app/` at the move-up). The panel
	// refuses installing over an ACTIVE install (409 install_exists), and a
	// reinstall always follows a delete, so any leftover here is dead garbage
	// from a failed/half-deleted attempt — never live data. Clear the known
	// app entries (plus a stale staging dir) first so the extract + move +
	// flatten always land on a clean slate. Same top-level set the delete
	// handler enumerates; rm -rf on a missing path is a harmless no-op.
	cleanTargets := make([]string, 0, len(invoiceshelfTopLevel)+1)
	cleanTargets = append(cleanTargets, shellQuote(filepath.Join(installPath, "InvoiceShelf")))
	for _, e := range invoiceshelfTopLevel {
		cleanTargets = append(cleanTargets, shellQuote(filepath.Join(installPath, e)))
	}
	preClean := "rm -rf " + strings.Join(cleanTargets, " ")
	if out, err := runBoundedOutput(buildSystemdRunShell(ctx, req.OSUser, preClean), 0); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("pre-clean stale install: %v (%s)", err, truncateStr(string(out), 512))}
	}

	// unzip has no --strip-components; extract then move InvoiceShelf/* up.
	if out, err := runBoundedOutput(buildSystemdRunCmd(ctx, req.OSUser, "unzip", "-q", "-o", zipPath, "-d", installPath), 0); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("unzip: %v (%s)", err, truncateStr(string(out), 512))}
	}
	// Move InvoiceShelf/{*,.*} to installPath, then flatten public/.
	moveUp := "shopt -s dotglob nullglob; mv " + shellQuote(filepath.Join(installPath, "InvoiceShelf")) + "/* " + shellQuote(installPath) + "/ && rmdir " + shellQuote(filepath.Join(installPath, "InvoiceShelf"))
	if out, err := runBoundedOutput(buildSystemdRunShell(ctx, req.OSUser, moveUp), 0); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("relocate app root: %v (%s)", err, truncateStr(string(out), 512))}
	}
	// Flatten public/ into the webroot (no-public-dir shape). Use a
	// merge-copy, not `mv public/*`: on a reinstall after a partial failure a
	// stale asset dir (e.g. favicons/) can already sit at the webroot, and
	// `mv` refuses to overwrite a non-empty directory — so the retry died at
	// "flatten public/: mv: cannot overwrite '.../favicons': Directory not
	// empty" (GH #1042). `cp -a public/.` merges the fresh assets over any
	// leftover (overwriting files, recursing into existing dirs) and then drops
	// public/, so the flatten is idempotent without needing a manual delete
	// first. Deliberately does NOT wipe the webroot — a real reinstall keeps
	// the tenant's storage/ (uploaded invoices) intact.
	flatten := "cp -a " + shellQuote(filepath.Join(installPath, "public")) + "/. " + shellQuote(installPath) + "/ && rm -rf " + shellQuote(filepath.Join(installPath, "public"))
	if out, err := runBoundedOutput(buildSystemdRunShell(ctx, req.OSUser, flatten), 0); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("flatten public/: %v (%s)", err, truncateStr(string(out), 512))}
	}
	// Rewrite the front controller for the flattened layout. Two changes vs
	// stock: (a) the bootstrap/autoload paths lose the "/../" now that
	// index.php sits at the app root, and (b) usePublicPath(__DIR__) tells
	// Laravel the PUBLIC path IS the install root — without it public_path()
	// still resolves to <root>/public (gone after flatten), which 500s the
	// Vite manifest lookup (`public/build/manifest.json`) on the very first
	// page. Found in live serving validation.
	indexPHP := "<?php\n" +
		"use Illuminate\\Http\\Request;\n" +
		"define('LARAVEL_START', microtime(true));\n" +
		"if (file_exists($maintenance = __DIR__.'/storage/framework/maintenance.php')) { require $maintenance; }\n" +
		"require __DIR__.'/vendor/autoload.php';\n" +
		"$app = require_once __DIR__.'/bootstrap/app.php';\n" +
		"$app->usePublicPath(__DIR__);\n" +
		"$app->handleRequest(Request::capture());\n"
	if err := dokuwikiWriteUserFile(ctx, req.OSUser, filepath.Join(installPath, "index.php"), indexPHP, "0644"); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}

	// .env from operator inputs. APP_KEY comes from key:generate below.
	appURL := strings.TrimSuffix(req.SiteURL, "/")
	env := "APP_ENV=production\n" +
		"APP_DEBUG=false\n" +
		"APP_NAME=" + envQuoted(req.SiteTitle) + "\n" +
		"APP_URL=" + appURL + "\n" +
		"APP_KEY=\n" +
		"APP_TIMEZONE=UTC\n" +
		"APP_LOCALE=en\n" +
		"DB_CONNECTION=mysql\n" +
		"DB_HOST=" + dbHost + "\n" +
		"DB_PORT=3306\n" +
		"DB_DATABASE=" + req.DBName + "\n" +
		"DB_USERNAME=" + req.DBUser + "\n" +
		"DB_PASSWORD=" + envQuoted(req.DBPassword) + "\n" +
		// File-backed session + sync queue avoid the Laravel `sessions` /
		// `jobs` tables that InvoiceShelf's migrations do NOT ship — a DB
		// session driver 500s on a missing `sessions` table (found in the
		// live serving validation). File sessions live under the app's
		// storage/, denied from the web by the nginx snippet.
		"SESSION_DRIVER=file\n" +
		"SESSION_DOMAIN=" + domain + "\n" +
		"SANCTUM_STATEFUL_DOMAINS=" + domain + "\n" +
		"CACHE_STORE=file\n" +
		"QUEUE_CONNECTION=sync\n" +
		"TRUSTED_PROXIES=*\n"
	// Owner-only: .env holds the app key and DB credentials (sensitiveFileMode).
	if err := dokuwikiWriteUserFile(ctx, req.OSUser, filepath.Join(installPath, ".env"), env, "0600"); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}

	php := phpCLIFor(req.OSUser)
	// artisan steps. Each runs as the OS user with cwd=installPath.
	artisan := func(timeout time.Duration, args ...string) error {
		full := append([]string{php, filepath.Join(installPath, "artisan")}, args...)
		cmd := buildSystemdRunCmd(ctx, req.OSUser, full...)
		cmd.Dir = installPath
		if out, err := runBoundedOutput(cmd, 0); err != nil {
			return fmt.Errorf("artisan %s: %w (%s)", strings.Join(args, " "), err, truncateStr(string(out), 1024))
		}
		return nil
	}
	if err := artisan(2*time.Minute, "key:generate", "--force"); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	if err := artisan(10*time.Minute, "migrate", "--force", "--seed"); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	// `artisan storage:link` stays skipped — after the public/ flatten
	// there is no public/ dir for its target, and a symlink named
	// `storage` cannot coexist with the real storage/ directory at the
	// flattened webroot anyway. Uploads are served instead by an nginx
	// alias in writeInvoiceShelfNginx: /storage/ -> storage/app/public/
	// (GH #1042 — before that alias existed, the hardening denied
	// /storage/ outright and every upload 404'd: "we can upload but it
	// never shows").

	// Patch the seeded super-admin to the operator's identity + mark the
	// onboarding complete. The stock UsersTableSeeder created a working
	// admin/company/roles; we only rewrite the login credentials and the
	// company name, then flip profile_complete so the wizard is skipped.
	// Password + title reach the tinker script as environment variables
	// that the PHP runner sets in-process from stdin, never on a command
	// line or in the unit's environment (php_script_run.go).
	//
	// psysh (tinker's REPL) insists on a writable config dir under
	// $XDG_CONFIG_HOME and exits 1 BEFORE running the script when it
	// can't create one ("Writing to directory ... is not allowed").
	// Jabali tenant homes are root-owned 0751 BY DESIGN, so psysh's
	// default $HOME/.config is unwritable for every fresh tenant and the
	// finalise step fails the whole install (GH #1042 follow-up — only
	// long-lived users with a pre-existing ~/.config/psysh ever got past
	// it). Give psysh a fresh private folder instead: made by the agent
	// under the staging root, handed to the tenant by descriptor, and
	// removed after the run (invoiceshelfFinalise).
	if out, err := invoiceshelfFinalise(ctx, req, php, installPath); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("finalise admin: %v (%s)", err, truncateStr(string(out), 1024))}
	}

	// Cache the route table (GH #897). This is Laravel's production
	// best-practice, and here it is load-bearing: jabali's Snuffleupagus
	// hooks override zend_execute_ex, which under the PHP-FPM SAPI defers
	// a discarded temporary's __destruct to script shutdown. Laravel
	// registers every Route::resource() from exactly that pattern
	// (PendingResourceRegistration::__destruct), so under FPM the CRUD
	// routes land AFTER route matching and every /api/v1/<resource> 404s
	// ("route could not be found" on each nav click). route:cache is built
	// here in the CLI SAPI — where destructor timing is correct — and FPM
	// then serves the baked table without re-running registration, so the
	// resource routes exist. Fatal on failure: without a valid cache the app
	// serves 404s on every CRUD route, so a broken cache is a broken install
	// and must surface here rather than ship silently.
	if err := artisan(2*time.Minute, "route:cache"); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}

	if err := writeInvoiceShelfNginx(ctx, domain, req.OSUser, req.Subdirectory, installPath); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("nginx snippet: %v", err)}
	}

	return invoiceshelfInstallResp{Version: invoiceshelfVersion}, nil
}

// envQuoted double-quotes a .env value and strips characters that would
// break the line (quotes, CR/LF). Passwords/titles never legitimately
// carry these.
func envQuoted(s string) string {
	s = strings.NewReplacer("\"", "", "\r", "", "\n", "").Replace(s)
	return "\"" + s + "\""
}

func invoiceshelfDownload(ctx context.Context, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, invoiceshelfTarballURL, nil)
	if err != nil {
		return fmt.Errorf("invoiceshelf download: build request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("invoiceshelf download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("invoiceshelf download: HTTP %d from %s", resp.StatusCode, invoiceshelfTarballURL)
	}
	f, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("invoiceshelf download: create %s: %w", dest, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		return fmt.Errorf("invoiceshelf download: copy: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != invoiceshelfTarballSHA {
		return fmt.Errorf("invoiceshelf download: SHA256 mismatch: got %s want %s", got, invoiceshelfTarballSHA)
	}
	return nil
}

func init() {
	RegisterAppInstaller("invoiceshelf", invoiceshelfInstallHandler)
}

// invoiceshelfFinaliseRun is the `artisan tinker` run that finalises the
// admin, reading the password and site settings with getenv().
func invoiceshelfFinaliseRun(req invoiceshelfInstallReq, php, installPath, psyshParent string) phpScriptRun {
	return phpScriptRun{
		OSUser: req.OSUser,
		PHP:    php,
		Script: filepath.Join(installPath, "artisan"),
		Args:   []string{"tinker", "--execute=" + invoiceshelfFinaliseTinker(req.AdminEmail)},
		Env: map[string]string{
			"IS_ADMIN_PASS":   req.AdminPass,
			"IS_SITE_TITLE":   req.SiteTitle,
			"IS_CURRENCY":     req.Currency,
			"IS_COUNTRY":      req.Country,
			"XDG_CONFIG_HOME": filepath.Join(psyshParent, "home"),
			"PSYSH_CONFIG":    filepath.Join(psyshParent, "psysh-config.php"),
		},
		Dir: installPath,
	}
}

// invoiceshelfFinaliseTinker builds the post-seed finalisation script. Only
// admin_email is interpolated (character-checked upstream); every other
// value travels via env so it can never break out of a PHP string literal.
//
// GH #1042 additions on top of the original credential patch:
//   - $u->name: the stock UsersTableSeeder ships a placeholder identity
//     ("Jane Doe") which stayed visible in the UI — the reporter's "random
//     admin user". The login is the email; the display name becomes a
//     neutral constant.
//   - currency: the seeder hardcodes KWD and the skipped onboarding wizard
//     is where a currency would normally be picked. Resolve the requested
//     ISO code against the app's own currencies table; an unknown code
//     leaves the seeded default rather than failing the install.
//   - country (GH #1042 follow-up): the wizard's company-info step stores
//     the country as the company's address row (country_id → countries
//     table). Mirror that: resolve the alpha-2 code and create the address
//     row the app expects. Unknown code leaves no address, same as a
//     wizard install where the step was skipped.
func invoiceshelfFinaliseTinker(adminEmail string) string {
	return `$u = App\Models\User::where('role','super admin')->first();` +
		`$u->email = '` + adminEmail + `';` +
		`$u->name = 'Administrator';` +
		`$u->password = getenv('IS_ADMIN_PASS');` +
		`$u->save();` +
		`$c = App\Models\Company::where('owner_id',$u->id)->first();` +
		`if($c){ $c->name = getenv('IS_SITE_TITLE'); $c->save(); }` +
		`$cur = App\Models\Currency::where('code', getenv('IS_CURRENCY'))->first();` +
		`if($c && $cur){ App\Models\CompanySetting::setSettings(['currency' => $cur->id], $c->id); }` +
		`$ct = App\Models\Country::where('code', getenv('IS_COUNTRY'))->first();` +
		`if($c && $ct){ $a = $c->address()->firstOrNew([]); $a->country_id = $ct->id; $c->address()->save($a); }` +
		`App\Models\Setting::setSetting('profile_complete','COMPLETED');`
}

// Seams for tests.
var (
	psyshStagingDir          = stagingMkdirTemp
	psyshLookupIDs           = lookupPsyshUserIDs
	invoiceshelfFinaliseExec = func(ctx context.Context, r phpScriptRun) ([]byte, error) { return r.run(ctx) }
)

func lookupPsyshUserIDs(osUser string) (uint32, uint32, error) {
	u, err := user.Lookup(osUser)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return 0, 0, err
	}
	return uint32(uid), uint32(gid), nil
}

// invoiceshelfFinalise runs the tinker finalise step with a fresh private
// config folder that is removed afterwards, whatever the outcome.
func invoiceshelfFinalise(ctx context.Context, req invoiceshelfInstallReq, php, installPath string) ([]byte, error) {
	parent, err := newPsyshDirs(req.OSUser)
	if parent != "" {
		defer func() { _ = os.RemoveAll(parent) }()
	}
	if err != nil {
		return nil, fmt.Errorf("psysh config dir: %w", err)
	}
	return invoiceshelfFinaliseExec(ctx, invoiceshelfFinaliseRun(req, php, installPath, parent))
}

// newPsyshDirs makes a random root-owned parent (0755, so the tenant can
// traverse it) holding an empty root-owned psysh config file and, for the
// tenant, a 0700 "home" dir. The tenant dir is created and handed over by
// descriptor, never by path. The parent is returned even on error so the
// caller can remove it.
func newPsyshDirs(osUser string) (string, error) {
	uid, gid, err := psyshLookupIDs(osUser)
	if err != nil {
		return "", err
	}
	parent, err := psyshStagingDir("psysh-")
	if err != nil {
		return "", err
	}
	pfd, err := unix.Open(parent, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return parent, fmt.Errorf("open %s: %w", parent, err)
	}
	defer unix.Close(pfd)
	if err := unix.Mkdirat(pfd, "home", 0o700); err != nil {
		return parent, fmt.Errorf("mkdir home: %w", err)
	}
	hfd, err := unix.Openat(pfd, "home", unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return parent, fmt.Errorf("open home: %w", err)
	}
	defer unix.Close(hfd)
	var st unix.Stat_t
	if err := unix.Fstat(hfd, &st); err != nil {
		return parent, fmt.Errorf("stat home: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || int(st.Uid) != os.Geteuid() {
		return parent, fmt.Errorf("home is not the directory just created")
	}
	if err := unix.Fchown(hfd, int(uid), int(gid)); err != nil {
		return parent, fmt.Errorf("chown home: %w", err)
	}
	if err := unix.Fchmod(hfd, 0o700); err != nil {
		return parent, fmt.Errorf("chmod home: %w", err)
	}
	cfg := filepath.Join(parent, "psysh-config.php")
	f, err := os.OpenFile(cfg, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o644)
	if err != nil {
		return parent, fmt.Errorf("psysh config: %w", err)
	}
	_, werr := f.WriteString("<?php return [];\n")
	if cerr := f.Chmod(0o644); werr == nil {
		werr = cerr
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return parent, fmt.Errorf("psysh config: %w", werr)
	}
	return parent, nil
}
