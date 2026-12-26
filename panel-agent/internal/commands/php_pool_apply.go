package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/phpinidirectives"
	"golang.org/x/sys/unix"
)

// phpPoolApplyParams is the input shape for php.pool.apply.
type phpPoolApplyParams struct {
	Username   string `json:"username"`
	PHPVersion string `json:"php_version"`
	Additive   bool   `json:"additive,omitempty"` // M35.8: keep other-version pools for this user
	// Slug is the pool/instance identity used for all on-disk paths and the
	// systemd instance name (GH #329). Empty => the legacy per-user default
	// pool: slug == username, byte-identical to pre-#329 behaviour. A
	// non-empty slug (e.g. "alice-php8.2") provisions an ADDITIONAL versioned
	// master alongside the default one; user=/group= in the pool conf stay the
	// real OS user (the jabali-pma opaque-instance pattern), so privilege is
	// unchanged — only the PHP version differs.
	Slug                           string `json:"slug,omitempty"`
	PmMode                         string `json:"pm_mode"`
	PmMaxChildren                  uint32 `json:"pm_max_children"`
	ProcessIdleTimeoutSeconds      uint32 `json:"process_idle_timeout_seconds"`
	PmStartServers                 uint32 `json:"pm_start_servers"`
	PmMinSpareServers              uint32 `json:"pm_min_spare_servers"`
	PmMaxSpareServers              uint32 `json:"pm_max_spare_servers"`
	PmMaxRequests                  uint32 `json:"pm_max_requests"`
	RequestTerminateTimeoutSeconds uint32 `json:"request_terminate_timeout_seconds"`
	// SlowlogTimeoutSeconds (GH #1332 item 12): >0 enables the pool slow log with
	// this request threshold. The slowlog PATH is derived here from the slug —
	// never accepted over the wire — and lands under the tenant-owned
	// /home/<user>/logs so the tenant-run FPM master can write it.
	SlowlogTimeoutSeconds uint32 `json:"slowlog_timeout_seconds,omitempty"`
	AdminValues           []KV   `json:"admin_values"`
	AdminFlags            []KV   `json:"admin_flags"`
	// DisableFunctions (GH #402) overrides the php_admin_value[disable_functions]
	// line. nil = caller did not specify -> the safe default (#401) is used;
	// "" = explicit admin opt-out (emit no line); any other value is rendered
	// verbatim. Admin-only channel: bypasses the tenant-facing
	// forbiddenDirectives guard (which still rejects disable_functions in
	// admin_values), so a tenant can never shorten their own blocklist.
	DisableFunctions *string `json:"disable_functions"`
	// ExtraExtensions are opt-in PHP extensions to load for this pool only (GH
	// #1332 item 16), rendered as php_admin_value[extension]=<name>.so. Names
	// are validated here (regex + the .so must exist) — an unknown or missing
	// one is skipped, never rendered raw. Panel-controlled channel: it bypasses
	// the tenant admin_values allowlist (which has no "extension" entry) exactly
	// like disable_functions does.
	ExtraExtensions []string `json:"extra_extensions,omitempty"`
	// XdebugEnabled (GH #1332 item 9) turns Xdebug on for THIS pool via a per-slug
	// PHP_INI_SCAN_DIR ini (fpm-exec sets the scan dir). Safe modes only — no
	// step-debug/remote-connect. Requires xdebug.so installed; the agent refuses
	// to enable it otherwise so the master can't crash-loop on a missing .so.
	XdebugEnabled bool `json:"xdebug_enabled,omitempty"`
	// Sites are the domains bound to this pool (GH #2680). Each gets its own
	// pool section and socket; the account section keeps its own socket.
	Sites []poolSite `json:"sites"`
	// ProcessMax is the master-wide process.max (GH #2680): the account's
	// pm.max_children, so the sites' caps share the same total.
	ProcessMax uint32 `json:"process_max"`
}

// phpExtNameRE bounds an extension name to a safe module identifier before it is
// turned into "<name>.so" and rendered into the pool conf.
var phpExtNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// KV represents a key-value pair for ini directives.
type KV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// phpPoolApplyResponse is the output shape for php.pool.apply.
type phpPoolApplyResponse struct {
	SocketPath string `json:"socket_path"`
	PoolName   string `json:"pool_name"`
}

// defaultRequestTerminateTimeoutSeconds is what a pool's request_terminate_timeout
// of 0 renders as. nginx gives up on a PHP request after fastcgi_read_timeout
// (60 s, 300 s on Nextcloud vhosts), but FPM keeps running it, and
// max_execution_time counts only CPU time, so a worker blocked on a lock or the
// network never ends; enough of them leave the site with no free worker. This
// ends such a request a little after the longest nginx wait.
const defaultRequestTerminateTimeoutSeconds = 330

// requestTerminateTimeout is the pool's request_terminate_timeout: its own value,
// or the default when the panel sends 0.
func requestTerminateTimeout(seconds uint32) uint32 {
	if seconds == 0 {
		return defaultRequestTerminateTimeoutSeconds
	}
	return seconds
}

// phpPoolSpecTemplate represents the template data for rendering the pool config.
type phpPoolSpecTemplate struct {
	PoolName                       string
	User                           string
	Group                          string
	SocketPath                     string
	PmMode                         string
	PmMaxChildren                  uint32
	ProcessIdleTimeoutSeconds      uint32
	PmStartServers                 uint32
	PmMinSpareServers              uint32
	PmMaxSpareServers              uint32
	PmMaxRequests                  uint32
	RequestTerminateTimeoutSeconds uint32
	SlowlogTimeoutSeconds          uint32
	SlowlogPath                    string
	AdminValues                    []KV
	AdminFlags                     []KV
	DisableFunctions               string
}

// phpVersionRegex validates PHP version format: X.Y where X and Y are digits.
var phpVersionRegex = regexp.MustCompile(`^\d+\.\d+$`)

// phpPoolUsernameRegex validates PHP pool username format: must start with lowercase
// letter, contain only lowercase letters, digits, underscores, max 32 chars.
var phpPoolUsernameRegex = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// phpPoolSlugRegex validates a pool slug (GH #329). Superset of the username
// regex that also permits the "-php<X.Y>" versioned suffix (dot + hyphen).
// Panel constructs slugs as "<user>-php<version>"; the regex is defense in
// depth against a malformed slug ever reaching a filesystem path.
var phpPoolSlugRegex = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,79}$`)

// adminValueAllowlist is the set of allowed php_admin_value directives. The
// list lives in internal/phpinidirectives, which panel-api checks too before
// it saves or sends an override; this agent check stays the last gate.
var adminValueAllowlist = phpinidirectives.AdminValues

// adminFlagAllowlist is the set of allowed php_admin_flag directives.
var adminFlagAllowlist = phpinidirectives.AdminFlags

// defaultDisableFunctions is the GH #401 command-exec lockdown: the safe,
// non-overridable php_admin_value[disable_functions] applied to every pool
// unless an admin opts the owner's package out (GH #402, params.DisableFunctions
// == ""). Single source of truth — the template renders {{.DisableFunctions}},
// it is NOT hard-coded in the .tmpl anymore. Blocks process-spawning only;
// curl/file_get_contents stay enabled (WordPress HTTP API).
const defaultDisableFunctions = "exec,passthru,shell_exec,system,proc_open,popen,pcntl_exec,pcntl_fork,proc_nice,dl"

// forbiddenDirectives are directives that must never appear in overrides,
// even if they pass the allowlist check. Belt-and-suspenders defense.
var forbiddenDirectives = phpinidirectives.Forbidden

// beltAndSuspendersCheck performs a final check on directive names to ensure
// no jailbreak-relevant directives slip through.
func isForbiddenDirective(name string) bool {
	if forbiddenDirectives[name] {
		return true
	}
	// Also reject any name containing a newline, regardless of allowlist.
	if strings.ContainsAny(name, "\n\r") {
		return true
	}
	return false
}

// hasControlChar reports whether s holds an ASCII control character
// (newline, carriage return, NUL, tab, DEL, ...).
func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// validatePoolIniOverrides checks the admin_values and admin_flags a pool
// apply renders into the pool conf: directive names against the allowlists and
// forbiddenDirectives, values for control characters, flags for on/off.
func validatePoolIniOverrides(values, flags []KV) *agentwire.AgentError {
	// Validate admin_values directives.
	for _, av := range values {
		if isForbiddenDirective(av.Name) {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("forbidden directive: %s", av.Name),
			}
		}
		if !adminValueAllowlist[av.Name] {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("unknown admin_value directive: %s", av.Name),
			}
		}
		// The value is rendered raw into the pool conf: a newline would start
		// a new line past the directive allowlist and forbiddenDirectives
		// (e.g. php_admin_value[open_basedir] = /).
		if hasControlChar(av.Value) {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("admin_value %s: value contains a control character", av.Name),
			}
		}
		// OPcache sizing goes into an ini file the master reads at startup
		// (GH #2466): only a plain size, count or JIT mode word.
		if !phpinidirectives.ValidStartupValue(av.Name, av.Value) {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("admin_value %s: invalid value %q", av.Name, av.Value),
			}
		}
	}

	// Validate admin_flags directives and values.
	for _, af := range flags {
		if isForbiddenDirective(af.Name) {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("forbidden directive: %s", af.Name),
			}
		}
		if !adminFlagAllowlist[af.Name] {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("unknown admin_flag directive: %s", af.Name),
			}
		}
		if af.Value != "on" && af.Value != "off" {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: fmt.Sprintf("admin_flag value must be 'on' or 'off', got: %s", af.Value),
			}
		}
	}
	return nil
}

// globDeletePoolFiles removes pool files for the given username, optionally
// keeping the named version intact. Pass excludeVersion="" for the legacy
// wipe-all-versions behavior; pass a concrete version to leave that one
// in place — used by M35.8 per-domain PHP restore so multi-version pools
// for a single user coexist. Returns a map of PHP versions whose pool
// files were deleted (for subsequent reload).
func globDeletePoolFiles(username string, excludeVersion ...string) (map[string]bool, error) {
	pattern := filepath.Join(phpEtcRoot, "*", "fpm", "pool.d", fmt.Sprintf("jabali-%s.conf", username))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("glob failed: %w", err)
	}
	keep := map[string]bool{}
	for _, v := range excludeVersion {
		if v != "" {
			keep[v] = true
		}
	}

	deletedVersions := make(map[string]bool)
	for _, path := range matches {
		// Extract the PHP version relative to the configurable PHP root.
		rel, err := filepath.Rel(phpEtcRoot, path)
		if err != nil {
			return nil, fmt.Errorf("resolve pool version for %s: %w", path, err)
		}
		version := strings.SplitN(rel, string(filepath.Separator), 2)[0]
		if keep[version] {
			continue
		}
		if version != "" {
			deletedVersions[version] = true
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to remove %s: %w", path, err)
		}
	}
	return deletedVersions, nil
}

// systemctlDetail returns systemctl's own first output line as " (…)" for an
// error message, or "" when it printed nothing. GH #1820: "exit status 1"
// alone hid the cause; systemctl says e.g. "Job for … failed because of
// unavailable resources or another system error." The pool's last_error is
// what the panel shows, so this is the line an admin acts on.
func systemctlDetail(out []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	line = strings.TrimSpace(line)
	if line == "" {
		return ""
	}
	if len(line) > 300 {
		line = textcut.Bytes(line, 300) + "…"
	}
	return " (" + line + ")"
}

// restartOrReloadUserFPM restarts or reloads the slug's FPM master. Without
// restart it reloads (USR2); if the reload fails because the unit is not
// loaded or not active, it restarts. Also enables the service for auto-start
// on boot. A master that must get a socket it does not hold yet needs the
// restart: a reload re-executes php-fpm with only the sockets it holds.
func restartOrReloadUserFPM(ctx context.Context, username string, restart bool) error {
	// Skip systemctl operations in test environments.
	if os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") != "" {
		return nil
	}

	// The pool's config test first (php_pool_conftest.go): a pool that fails
	// it is not started, and a running master is left as it is.
	if err := gateFPMStart(ctx, username); err != nil {
		return err
	}

	serviceName := fmt.Sprintf("jabali-fpm@%s.service", username)
	// A master that systemd gave up on (start limit) refuses both reload and
	// restart until its failure is cleared (GH #2680 C). And a deliberate
	// restart must not count toward that limit: each change to an OPcache
	// startup directive restarts the master, and a few quick saves would
	// leave it failed, the sites' PHP down (GH #2698). So clear it first, for
	// every master. It fails harmlessly for a unit systemd hasn't loaded yet.
	_ = execCommandContext(ctx, "systemctl", "reset-failed", serviceName).Run()
	// Its socket units likewise (a trigger limit hit while the master was
	// down): the start of the master starts them again.
	resetFailedPoolSockets(ctx, username)

	if !restart {
		reloadCmd := execCommandContext(ctx, "systemctl", "reload", serviceName)
		if out, err := reloadCmd.CombinedOutput(); err != nil {
			// Reload failed; check if unit is not loaded or inactive, then restart.
			// Otherwise return the error.
			isActiveCmd := execCommandContext(ctx, "systemctl", "is-active", serviceName)
			if aerr := isActiveCmd.Run(); aerr != nil {
				// Unit not loaded or inactive; fall through to restart.
			} else {
				// Unit is active but reload failed — this is an error. GH #1820:
				// this wrapped the is-active result (nil) instead of the reload
				// error, so the pool's last_error read "%!w(<nil>)".
				return fmt.Errorf("failed to reload %s: %w%s%s", serviceName, err, systemctlDetail(out), tasksLimitSuffix(ctx, serviceName))
			}
		} else {
			// Reload succeeded; enable and return.
			_ = execCommandContext(ctx, "systemctl", "enable", "--quiet", serviceName).Run()
			return nil
		}
	}

	// Restart.
	restartCmd := execCommandContext(ctx, "systemctl", "restart", serviceName)
	if out, err := restartCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to restart %s: %w%s%s", serviceName, err, systemctlDetail(out), tasksLimitSuffix(ctx, serviceName))
	}

	// Enable the service for auto-start on boot.
	enableCmd := execCommandContext(ctx, "systemctl", "enable", "--quiet", serviceName)
	if err := enableCmd.Run(); err != nil {
		return fmt.Errorf("failed to enable %s: %w", serviceName, err)
	}

	return nil
}

// readVersionPinFile reads the version pin from disk, or returns empty string if not found.
func readVersionPinFile(username string) (string, error) {
	verPinRoot := os.Getenv("JABALI_PHP_VER_PIN_ROOT")
	if verPinRoot == "" {
		verPinRoot = "/etc/jabali-panel/user-phpver"
	}
	verPinPath := filepath.Join(verPinRoot, username)
	data, err := os.ReadFile(verPinPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to read version pin: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// writeVersionPinFile writes the version pin to disk.
func writeVersionPinFile(username, version string) error {
	verPinRoot := os.Getenv("JABALI_PHP_VER_PIN_ROOT")
	if verPinRoot == "" {
		verPinRoot = "/etc/jabali-panel/user-phpver"
	}
	if err := os.MkdirAll(verPinRoot, 0755); err != nil {
		return fmt.Errorf("failed to create version pin dir: %w", err)
	}
	verPinPath := filepath.Join(verPinRoot, username)
	if err := writeFileAtomically(verPinPath, []byte(version+"\n"), 0644); err != nil {
		return fmt.Errorf("failed to write version pin: %w", err)
	}
	return nil
}

// writePerUserFPMConfig writes the per-user FPM config that includes only this user's pool.
func writePerUserFPMConfig(username, version string, processMax uint32) error {
	fpmConfRoot := os.Getenv("JABALI_FPM_CONFIG_ROOT")
	if fpmConfRoot == "" {
		fpmConfRoot = "/etc/jabali-panel/fpm"
	}
	if err := os.MkdirAll(fpmConfRoot, 0755); err != nil {
		return fmt.Errorf("failed to create fpm config dir: %w", err)
	}

	fpmConfPath := filepath.Join(fpmConfRoot, username+".conf")
	poolConfigPath := filepath.Join(phpEtcRoot, version, "fpm", "pool.d", "jabali-"+username+".conf")

	// process.max caps the workers of all pools in this master (GH #2680).
	processMaxLine := ""
	if processMax > 0 {
		processMaxLine = fmt.Sprintf("process.max = %d\n", processMax)
	}

	// No pid file: the pool's socket directory under /run/php is root's (its
	// sockets are systemd's), and systemd tracks the master itself.
	confContent := fmt.Sprintf(`[global]
error_log = /var/log/php-fpm-%s.log
daemonize = no
; A reload lets running requests finish for up to 10 s (GH #2680). At the
; default 0 they were left hanging; the account's sites wait at most this long.
process_control_timeout = 10s
%s
; Include only this user's pool file — prevents multi-master-loads-all-pools bug.
include=%s
`, username, processMaxLine, poolConfigPath)

	if err := writeFileAtomically(fpmConfPath, []byte(confContent), 0644); err != nil {
		return fmt.Errorf("failed to write per-user fpm config: %w", err)
	}
	return nil
}

// ensureVersionedFPMDropin writes the systemd drop-in for an additional
// versioned FPM master (GH #329) at
// /etc/systemd/system/jabali-fpm@<slug>.service.d/slice.conf. The content
// points the instance at the user's EXISTING slice and real OS user/group —
// identical to the default pool's drop-in (written by user.slice.ensure) but
// for the slug instance. Idempotent: only writes + daemon-reloads on change.
func ensureVersionedFPMDropin(ctx context.Context, slug, username string) error {
	dropinDir := filepath.Join(systemdRoot(), fmt.Sprintf("jabali-fpm@%s.service.d", slug))
	if err := os.MkdirAll(dropinDir, 0755); err != nil {
		return fmt.Errorf("mkdir drop-in dir: %w", err)
	}
	dropinPath := filepath.Join(dropinDir, "slice.conf")
	content := []byte(buildFPMDropinContent(username))
	if filesMatch(dropinPath, content) {
		return nil
	}
	if err := writeFileAtomically(dropinPath, content, 0644); err != nil {
		return fmt.Errorf("write drop-in: %w", err)
	}
	// A new instance drop-in requires a daemon-reload before the instance is
	// started so systemd picks up Slice=/User=/Group=.
	if os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") == "" {
		_ = execCommandContext(ctx, "systemctl", "daemon-reload").Run()
	}
	return nil
}

// userLogsHomeRoot is where tenant homes live; a var so tests can point it at
// a temp dir.
var userLogsHomeRoot = "/home"

func checkUserHomeExists(username string) *agentwire.AgentError {
	home := filepath.Join(userLogsHomeRoot, username)
	info, err := os.Lstat(home)
	if errors.Is(err, fs.ErrNotExist) {
		return &agentwire.AgentError{
			Code:    agentwire.CodeHomeMissing,
			Message: "the account home folder is missing; reprovision the user",
		}
	}
	if err != nil {
		return &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to inspect account home: %v", err),
		}
	}
	// Lstat deliberately rejects a symlink at the home path instead of
	// following it; pool application must never create tenant files elsewhere.
	if !info.IsDir() {
		return &agentwire.AgentError{
			Code:    agentwire.CodeFailedPrecondition,
			Message: "the account home folder is not a directory",
		}
	}
	return nil
}

// ensureUserLogsDir makes /home/<user>/logs (0750, tenant-owned) if missing and
// returns it (GH #1332 item 12). The per-user FPM master runs AS the tenant, so
// its slow log must live somewhere the tenant can write; this also sets up the
// per-domain log shortcut. Chown is best-effort — the dir already being
// tenant-owned (the common case) is fine.
//
// The agent runs as root and some tenants own their home, so nothing here
// follows a link: an existing logs entry must be a real directory (Lstat),
// only the last component is created (Mkdir, never a missing home) and the
// owner is set with Lchown.
func ensureUserLogsDir(username string) (string, error) {
	if !phpPoolUsernameRegex.MatchString(username) {
		return "", fmt.Errorf("invalid username %q", username)
	}
	u, err := lookupOSUser(username)
	if err != nil {
		return "", nil
	}
	dir := filepath.Join(userLogsHomeRoot, username, "logs")
	if err := os.Mkdir(dir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	_ = os.Lchown(dir, uid, gid)
	return dir, nil
}

// acquireLock acquires an exclusive flock on a per-user lock file with a 30-second timeout.
func acquireLock(username string) (*os.File, error) {
	lockDir := poolApplyLockDir
	if err := os.MkdirAll(lockDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create lock dir: %w", err)
	}

	lockPath := filepath.Join(lockDir, fmt.Sprintf("pool-apply-%s.lock", username))
	file, err := os.Create(lockPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create lock file: %w", err)
	}

	// Attempt to acquire exclusive lock with 30-second timeout.
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- unix.Flock(int(file.Fd()), unix.LOCK_EX)
	}()

	select {
	case err := <-doneCh:
		if err != nil {
			file.Close()
			return nil, fmt.Errorf("failed to acquire flock: %w", err)
		}
		return file, nil
	case <-time.After(30 * time.Second):
		file.Close()
		return nil, fmt.Errorf("lock acquisition timeout (30s) — stuck apply?")
	}
}

// Paths used by php.pool.apply. Package variables let tests use temporary
// filesystems without changing production paths or adding environment knobs.
var (
	poolApplyLockDir = "/run/jabali"
	phpFPMBinaryPath = func(version string) string {
		return fmt.Sprintf("/usr/sbin/php-fpm%s", version)
	}
)

func phpPoolApplyHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p phpPoolApplyParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate username.
	if !phpPoolUsernameRegex.MatchString(p.Username) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid username format",
		}
	}
	// Validate php_version format and check directory exists.
	if !phpVersionRegex.MatchString(p.PHPVersion) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid php_version format (expected X.Y)",
		}
	}

	// Resolve the pool slug (GH #329). Empty => legacy per-user default pool
	// (slug == username), byte-identical to pre-#329. A non-empty slug
	// provisions an additional versioned master. Validate as a safe path
	// component before any filesystem work.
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
	// A slug must belong to this account: a dedicated master of another user
	// would otherwise be written under this user's name (GH #2680).
	if usernameForSlug(slug) != p.Username {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "slug does not belong to this username",
		}
	}
	if err := refuseSystemSlug(p.Username, slug); err != nil {
		return nil, err
	}
	isVersioned := slug != p.Username

	for _, s := range p.Sites {
		if !ulidRE.MatchString(strings.ToUpper(s.ID)) {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: "invalid site id",
			}
		}
		if s.MaxChildren == 0 {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: "site max_children must be > 0",
			}
		}
	}

	poolDir := filepath.Join(phpEtcRoot, p.PHPVersion, "fpm", "pool.d")
	if info, err := os.Stat(poolDir); err != nil || !info.IsDir() {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("php version %s not installed", p.PHPVersion),
		}
	}

	// Validate pm_mode.
	pmModes := map[string]bool{"static": true, "ondemand": true, "dynamic": true}
	if !pmModes[p.PmMode] {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid pm_mode (must be static, ondemand, or dynamic)",
		}
	}

	// Validate pm_max_children.
	if p.PmMaxChildren == 0 {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "pm_max_children must be > 0",
		}
	}

	// Validate process_idle_timeout_seconds.
	if p.ProcessIdleTimeoutSeconds == 0 {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "process_idle_timeout_seconds must be > 0",
		}
	}

	// GH #339: dynamic pm requires start/spare sizing and FPM enforces
	// min_spare <= start <= max_spare <= max_children. Fail closed so a bad
	// combo never reaches FPM (which would refuse to start the pool).
	if p.PmMode == "dynamic" {
		if p.PmStartServers == 0 || p.PmMinSpareServers == 0 || p.PmMaxSpareServers == 0 {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: "dynamic pm requires pm_start_servers, pm_min_spare_servers, pm_max_spare_servers > 0",
			}
		}
		if !(p.PmMinSpareServers <= p.PmStartServers &&
			p.PmStartServers <= p.PmMaxSpareServers &&
			p.PmMaxSpareServers <= p.PmMaxChildren) {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: "dynamic pm requires pm_min_spare_servers <= pm_start_servers <= pm_max_spare_servers <= pm_max_children",
			}
		}
	}

	if err := validatePoolIniOverrides(p.AdminValues, p.AdminFlags); err != nil {
		return nil, err
	}

	// The config dir can exist without the FPM binary (a partial install, or a
	// version whose CLI-only packages landed). fpm-exec would then crash-loop
	// the master with a bare exit 127. Fail fast with a clear message so the
	// pool lands in "error" with an actionable reason instead (GH #329). Checked
	// after argument validation so a bad request still returns InvalidArgument.
	fpmBinary := phpFPMBinaryPath(p.PHPVersion)
	if _, err := os.Stat(fpmBinary); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeFailedPrecondition,
			Message: fmt.Sprintf("php-fpm binary for %s not installed (%s missing) — install php%s-fpm", p.PHPVersion, fpmBinary, p.PHPVersion),
		}
	}
	userLock, err := acquireUserLifecycleLock(p.Username, false)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("user lifecycle lock failed: %v", err)}
	}
	defer userLock.Close()

	// Acquire per-slug flock to serialize pool-apply operations. Keying on the
	// slug (not the user) lets the default pool and a versioned pool for the
	// same user apply independently without blocking each other.
	lockFile, err := acquireLock(slug)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("flock acquisition failed: %v", err),
		}
	}
	defer lockFile.Close()

	// Recheck account and home only after both locks. A delete holds the user
	// lock through removal, so a queued apply cannot recreate artifacts.
	if !osUserExists(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: fmt.Sprintf("user %s does not exist", p.Username)}
	}
	if err := checkUserHomeExists(p.Username); err != nil {
		if err.Code == agentwire.CodeHomeMissing {
			return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: fmt.Sprintf("user %s does not exist", p.Username)}
		}
		return nil, err
	}

	// Read old version before making changes.
	oldVersion, err := readVersionPinFile(slug)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to read old version: %v", err),
		}
	}

	// Delete stale pool files for this user. Legacy callers (operator
	// switches primary PHP version via the panel) wipe ALL (user, *)
	// pool files so only one survives. M35.8 migration restore needs
	// per-domain PHP — multiple versions co-exist; only the version
	// being upserted should be deleted-and-rewritten. The `additive`
	// flag toggles between the two: additive=true leaves other-version
	// pools intact; additive=false (legacy default) wipes everything.
	// The pool file written by this apply must survive cleanup even for the
	// legacy non-additive default-pool path.
	keep := []string{p.PHPVersion}
	// A versioned slug's glob (jabali-<user>-php<ver>.conf) only ever matches
	// its own single version dir, so this never touches the default pool or
	// any sibling version — it just rewrites this slug's own file.

	// Build pool config path and socket path.
	// Support JABALI_PHP_POOL_CONFIG_DIR env var for testing.
	poolConfigDir := os.Getenv("JABALI_PHP_POOL_CONFIG_DIR")
	if poolConfigDir == "" {
		poolConfigDir = filepath.Join(phpEtcRoot, p.PHPVersion, "fpm", "pool.d")
	}
	poolConfigPath := fmt.Sprintf("%s/jabali-%s.conf", poolConfigDir, slug)
	// Socket lives in a slug-owned subdir of /run/php (see fpm-pre-start).
	// For the default pool (slug == user) the path is the legacy
	// /run/php/jabali-<user>/fpm.sock, version-independent so its vhosts
	// survive a version switch without regen. A versioned slug gets its own
	// /run/php/jabali-<user>-php<ver>/fpm.sock (GH #329).
	socketPath := fmt.Sprintf("/run/php/jabali-%s/fpm.sock", slug)
	poolName := fmt.Sprintf("jabali-%s", slug)

	// Render the template.
	tmplPath := poolTemplatePath()
	tmplData, err := os.ReadFile(tmplPath)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to read pool template: %v", err),
		}
	}

	tmpl, err := template.New("pool").Parse(string(tmplData))
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to parse pool template: %v", err),
		}
	}

	// Resolve disable_functions: nil param -> the #401 safe default; a
	// non-nil value (incl. "") is the admin per-package decision (#402).
	// Reject control chars so a value can never break out of the pool-conf
	// line (defense-in-depth; the value comes from panel-api, not a tenant).
	disableFunctions := defaultDisableFunctions
	if p.DisableFunctions != nil {
		disableFunctions = *p.DisableFunctions
	}
	if strings.ContainsAny(disableFunctions, "\n\r\x00") {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "disable_functions contains control characters",
		}
	}
	// GH #1701: only comma-separated lowercase function names (the panel's
	// canonical form) ever reach the pool conf.
	if err := validateDisableFunctions(disableFunctions); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: err.Error()}
	}

	// The tenant-owned logs dir holds the PHP error logs of every pool (see
	// php_error_log.go): without it PHP falls back to FastCGI stderr. Made on
	// every apply, with the tenant's logrotate stanza; a failure here only
	// matters to the slow log below.
	logsDir, logsErr := ensureUserLogsDir(p.Username)
	if logsErr != nil {
		slog.Warn("php pool: tenant logs dir", "user", p.Username, "err", logsErr)
	} else if err := writePHPErrorLogrotate(p.Username); err != nil {
		slog.Warn("php pool: PHP error log rotation", "user", p.Username, "err", err)
	}

	// GH #1332 item 12: derive the slow-log path from the slug (never over the
	// wire) and ensure the tenant-owned logs dir exists so the tenant-run FPM
	// master can write it. Clamp defensively — the panel validates 0..600.
	var slowlogPath string
	slowlogTimeout := p.SlowlogTimeoutSeconds
	if slowlogTimeout > 600 {
		slowlogTimeout = 600
	}
	if slowlogTimeout > 0 {
		name := "php-slow.log"
		if isVersioned {
			name = "php-slow-" + slug + ".log"
		}
		if logsErr != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("ensure logs dir: %v", logsErr),
			}
		}
		slowlogPath = filepath.Join(logsDir, name)
	}

	// OPcache sizing is read by the master at startup, not from the pool
	// (GH #2466): it goes into the slug's own ini below, not the pool conf.
	poolValues, opcacheStartup := splitOpcacheStartupValues(p.AdminValues)

	spec := phpPoolSpecTemplate{
		PoolName:                       poolName,
		User:                           p.Username,
		Group:                          p.Username,
		SocketPath:                     socketPath,
		PmMode:                         p.PmMode,
		PmMaxChildren:                  p.PmMaxChildren,
		ProcessIdleTimeoutSeconds:      p.ProcessIdleTimeoutSeconds,
		PmStartServers:                 p.PmStartServers,
		PmMinSpareServers:              p.PmMinSpareServers,
		PmMaxSpareServers:              p.PmMaxSpareServers,
		PmMaxRequests:                  p.PmMaxRequests,
		RequestTerminateTimeoutSeconds: requestTerminateTimeout(p.RequestTerminateTimeoutSeconds),
		SlowlogTimeoutSeconds:          slowlogTimeout,
		SlowlogPath:                    slowlogPath,
		AdminValues:                    poolValues,
		AdminFlags:                     p.AdminFlags,
		DisableFunctions:               disableFunctions,
	}

	// GH #1332 item 16: load opt-in extra extensions for THIS pool via
	// php_admin_value[extension]=<name>.so (box-drilled: multiple such lines
	// accumulate). Panel-controlled channel like disable_functions — validate
	// the name and that the .so is actually installed; skip anything unknown so
	// a bad entry can never break the pool. Copy first: don't mutate the caller's
	// AdminValues backing array.
	if len(p.ExtraExtensions) > 0 {
		merged := make([]KV, 0, len(spec.AdminValues)+len(p.ExtraExtensions))
		merged = append(merged, spec.AdminValues...)
		seen := map[string]bool{}
		for _, ext := range p.ExtraExtensions {
			if !phpExtNameRE.MatchString(ext) || seen[ext] {
				continue
			}
			so := ext + ".so"
			if matches, _ := filepath.Glob("/usr/lib/php/*/" + so); len(matches) == 0 {
				continue
			}
			seen[ext] = true
			merged = append(merged, KV{Name: "extension", Value: so})
		}
		spec.AdminValues = merged
	}

	conf, siteSockets, keptDedicated, err := renderPoolSectionsEx(tmpl, spec, p.Sites)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to render pool template: %v", err),
		}
	}
	// The site sockets the new config listens on: only the sections it kept.
	wantSites, err := siteIDsOfSockets(slug, siteSockets)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}

	// Everything that can fail goes before the pool config is written; after
	// it only the restart or reload is left.

	// A versioned slug is an ADDITIONAL master; it needs its own systemd
	// slice drop-in (jabali-fpm@<slug>.service.d/slice.conf) pointing at the
	// SAME per-user slice + real OS user/group. The default pool's drop-in is
	// owned by user.slice.ensure, so only do this for versioned slugs (#329).
	if isVersioned {
		if err := ensureVersionedFPMDropin(ctx, slug, p.Username); err != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("failed to write versioned fpm drop-in: %v", err),
			}
		}
	}

	// GH #1332 item 9: manage the per-slug Xdebug ini before the (re)start.
	// fpm-exec adds /etc/php/<ver>/jabali-ext/<slug> to PHP_INI_SCAN_DIR, so an
	// ini dropped there enables Xdebug for THIS pool only. Refuse to enable when
	// xdebug.so is missing (a bad zend_extension line crash-loops the master).
	// The per-slug ini files the next three steps write, as they are now.
	iniSnaps := snapshotPoolIniFiles(p.PHPVersion, slug)
	xdebugChanged, xderr := applyPoolXdebug(p.PHPVersion, slug, p.Username, p.XdebugEnabled)
	if xderr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: xderr.Error()}
	}

	// GH #1701: a pool whose disable_functions leaves PHP Defense's exec bans
	// enabled loads its own PHP Defense rules without them, so the package's
	// decision holds in enforce mode too. Written before the reload below,
	// which is enough for the master to pick it up.
	if _, pderr := applyPoolPHPDefense(p.PHPVersion, slug, phpDefenseAllowFromDisabled(disableFunctions)); pderr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: pderr.Error()}
	}

	// GH #2466: the pool's OPcache sizing, in the slug's scan dir.
	opcacheChanged, operr := applyPoolOpcacheIni(p.PHPVersion, slug, opcacheStartup)
	if operr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: operr.Error()}
	}

	// The pool's socket units (php_pool_sockets.go), BEFORE the pool config:
	// sockets.conf lists every socket the config on disk listens on now and
	// every socket the new one will, so a master that starts at any point of
	// this apply gets all of its sockets. A pool whose master still binds its
	// sockets itself moves here; its master config loses its pid line first.
	socketMode := poolSocketMode(slug)
	heldSites, err := poolSiteSocketUnits(slug)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	listenSites, listenOK, err := poolListenSiteIDs(slug)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	if !listenOK {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "the pool config on disk listens on a socket that is not one of the pool's; the pool is left as it is"}
	}
	allSites := unionIDs(heldSites, listenSites, wantSites)
	// What this apply rewrites, as it is now: put back if the new render fails
	// its config test, so what is on disk always passes it.
	snaps := append(snapshotPoolFiles(slug, poolConfigPath, allSites), iniSnaps...)
	if !socketMode {
		if err := stripMasterPIDLine(slug); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
		}
	}
	if changed, err := writePoolSocketUnits(slug, allSites); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("failed to write pool socket units: %v", err)}
	} else if changed {
		if err := daemonReload(ctx); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
		}
	}

	// Atomically replace the pool config before deleting stale versions, so
	// render and write failures always leave a usable pool file on disk.
	if err := writeFileAtomically(poolConfigPath, []byte(conf), 0644); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to write pool config: %v", err),
		}
	}
	_, err = globDeletePoolFiles(slug, keep...)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to clean stale pools: %v", err),
		}
	}

	// Write the per-user FPM config (includes only this user's pool).
	// process.max = the sent budget + the caps of kept dedicated sections
	// (GH #2680 decision 2): the account shrinks only after the vhost flipped.
	if err := writePerUserFPMConfig(slug, p.PHPVersion, p.ProcessMax+keptDedicated); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to write per-user fpm config: %v", err),
		}
	}

	// Write the version pin file (keyed by slug).
	if err := writeVersionPinFile(slug, p.PHPVersion); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to write version pin: %v", err),
		}
	}

	// Per-user CLI php wrapper so the user's shell, Composer, wp-cli, and cron
	// resolve `php` to their pinned version (GH #184). This is the user's SHELL
	// php and belongs to the DEFAULT pool only — a per-domain versioned pool
	// must not repoint the shell. Best-effort: a failure here must not fail the
	// FPM apply (the web path is already converged).
	if !isVersioned {
		if err := ensureUserCLIPHP(p.Username, p.PHPVersion); err != nil {
			slog.Warn("per-user CLI php wrapper", "user", p.Username, "version", p.PHPVersion, "err", err)
		}
	}

	// Restart or reload the slug's FPM service. A restart is needed for a
	// master that must get a socket it does not hold (a pool that just moved
	// to socket units, a new site, a socket unit that is not active: a reload
	// keeps only the sockets the master holds), for a version change, and for
	// a changed Xdebug state or OPcache sizing (a USR2 reload never re-reads a
	// zend_extension, and the master sizes its shared memory only when it
	// starts).
	restart := !socketMode || oldVersion == "" || oldVersion != p.PHPVersion ||
		xdebugChanged || opcacheChanged || len(minusIDs(wantSites, heldSites)) > 0
	if !restart && !skipPoolSystemctl() && !poolSocketsActive(ctx, slug, wantSites) {
		restart = true
	}
	if err := restartOrReloadUserFPM(ctx, slug, restart); err != nil {
		// A failed config test of a pool that had a render before: back to
		// that one. A first apply has none; its files stay and the gate has
		// stopped its sockets.
		if isFPMConfTestError(err) && snaps[0].existed {
			rollbackPoolFiles(ctx, slug, snaps)
		}
		return nil, poolAgentError(err)
	}

	// Sockets of sites that left the pool go once the master has dropped them:
	// stop their units (RemoveOnStop deletes the socket files), remove the
	// units and list only the kept ones. Best effort: a socket left behind is
	// one nothing listens on, and the next apply tries again.
	if drop := minusIDs(allSites, wantSites); len(drop) > 0 {
		if err := stopSiteSockets(ctx, slug, drop); err != nil {
			slog.Warn("php pool: stop site sockets", "slug", slug, "err", err)
		}
		if err := removeSiteSocketUnitFiles(slug, drop); err != nil {
			slog.Warn("php pool: remove site socket units", "slug", slug, "err", err)
		}
		if _, err := writePoolSocketUnits(slug, wantSites); err != nil {
			slog.Warn("php pool: write sockets.conf", "slug", slug, "err", err)
		} else if err := daemonReload(ctx); err != nil {
			slog.Warn("php pool: daemon-reload", "slug", slug, "err", err)
		}
	}

	return phpPoolApplyResponse{
		SocketPath: socketPath,
		PoolName:   poolName,
	}, nil
}

// snapshotPoolFiles reads the files a php.pool.apply of slug rewrites: the
// master config first (snaps[0]; it did not exist before a first apply), then
// the pool configs of every version, the version pin, sockets.conf and the
// site socket units.
func snapshotPoolFiles(slug, poolConfigPath string, siteIDs []string) []fileSnapshot {
	paths := []string{filepath.Join(fpmConfigRoot(), slug+".conf"), poolConfigPath}
	if others, err := filepath.Glob(filepath.Join(phpEtcRoot, "*", "fpm", "pool.d", "jabali-"+slug+".conf")); err == nil {
		paths = append(paths, others...)
	}
	pinRoot := os.Getenv("JABALI_PHP_VER_PIN_ROOT")
	if pinRoot == "" {
		pinRoot = "/etc/jabali-panel/user-phpver"
	}
	paths = append(paths, filepath.Join(pinRoot, slug), poolSocketsDropin(slug))
	for _, id := range siteIDs {
		paths = append(paths, filepath.Join(systemdRoot(), siteSocketUnit(slug, id)))
	}
	return snapshotFiles(paths...)
}

// snapshotPoolIniFiles reads the per-slug ini files a php.pool.apply can write
// or remove under /etc/php/<ver>/jabali-ext/<slug>/: Xdebug, PHP Defense and
// the OPcache startup ini, for the apply's version and for any other version
// that has one.
func snapshotPoolIniFiles(version, slug string) []fileSnapshot {
	names := []string{poolXdebugIniName, phpDefensePoolIniName, phpPoolOpcacheIniName}
	var paths []string
	for _, name := range names {
		paths = append(paths, filepath.Join(phpEtcRoot, version, "jabali-ext", slug, name))
		if others, err := filepath.Glob(filepath.Join(phpEtcRoot, "*", "jabali-ext", slug, name)); err == nil {
			paths = append(paths, others...)
		}
	}
	seen := map[string]bool{}
	uniq := paths[:0]
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			uniq = append(uniq, p)
		}
	}
	return snapshotFiles(uniq...)
}

// rollbackPoolFiles puts the snapshots back and, when a unit file changed,
// reloads systemd. The master is not touched. Errors are logged: the
// config-test error is what the caller returns.
func rollbackPoolFiles(ctx context.Context, slug string, snaps []fileSnapshot) {
	changed, err := restoreFiles(snaps)
	if err != nil {
		slog.Warn("php pool: restore previous files after a failed config test", "slug", slug, "err", err)
	}
	root := systemdRoot() + string(filepath.Separator)
	for _, path := range changed {
		if strings.HasPrefix(path, root) {
			if err := daemonReload(ctx); err != nil {
				slog.Warn("php pool: daemon-reload after restoring unit files", "slug", slug, "err", err)
			}
			return
		}
	}
}

// poolXdebugIniName is the per-slug Xdebug ini.
const poolXdebugIniName = "20-xdebug.ini"

// applyPoolXdebug writes or removes the per-slug Xdebug ini (GH #1332 item 9),
// returning whether the on-disk state changed (so the caller can force a full
// restart). Safe modes only — develop/coverage/profile, never remote
// step-debug; profiler output goes to the tenant's ~/logs.
func applyPoolXdebug(version, slug, username string, enabled bool) (bool, error) {
	dir := filepath.Join(phpEtcRoot, version, "jabali-ext", slug)
	ini := filepath.Join(dir, poolXdebugIniName)
	_, statErr := os.Stat(ini)
	isOn := statErr == nil

	if !enabled {
		if !isOn {
			return false, nil
		}
		if err := os.Remove(ini); err != nil && !os.IsNotExist(err) {
			return false, fmt.Errorf("disable xdebug: %w", err)
		}
		return true, nil
	}

	// Enabling: xdebug.so must be installed or the master won't start.
	if m, _ := filepath.Glob("/usr/lib/php/*/xdebug.so"); len(m) == 0 {
		return false, fmt.Errorf("Xdebug is not installed on this server")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, fmt.Errorf("create xdebug scan dir: %w", err)
	}
	logsDir, err := ensureUserLogsDir(username)
	if err != nil {
		return false, fmt.Errorf("xdebug output dir: %w", err)
	}
	content := "; Managed by jabali (GH #1332 item 9). Safe modes only — no remote step-debug.\n" +
		"zend_extension=xdebug.so\n" +
		"xdebug.mode=develop,coverage,profile\n" +
		"xdebug.start_with_request=no\n" +
		"xdebug.output_dir=" + logsDir + "\n"
	if isOn {
		if cur, _ := os.ReadFile(ini); string(cur) == content {
			return false, nil // already in the desired state
		}
	}
	if err := os.WriteFile(ini, []byte(content), 0o644); err != nil {
		return false, fmt.Errorf("write xdebug ini: %w", err)
	}
	return true, nil
}

func init() {
	Default.Register("php.pool.apply", phpPoolApplyHandler)
}
