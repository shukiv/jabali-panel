package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
)

// System FPM pools (accountguard.SystemFPMSlugs, e.g. phpMyAdmin's "pma"
// pool seeded by install.sh) live under userPhpverDir but have no panel-user
// row: the orphan reaper must never reap them, and no hosting-account verb may
// write or remove their files.

// refuseSystemSlug fails closed when a verb names a system FPM pool, either
// as the account or as the slug (or a versioned form of one).
func refuseSystemSlug(names ...string) error {
	for _, n := range names {
		if n != "" && (accountguard.IsSystemFPMSlug(n) || accountguard.IsSystemFPMSlug(usernameForSlug(n))) {
			return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("%q is a server pool, not a hosting account", n)}
		}
	}
	return nil
}

// systemFPMPoolOSUser is the OS account a system pool's unit runs as (its
// slice.conf drop-in in install.sh: User=www-data). The system pools have no
// account of their own.
var systemFPMPoolOSUser = map[string]string{
	"pma": "www-data",
}

// fpmPoolOSUser is the OS account the master of slug runs as: the fixed account
// of a system pool, else the pool's owner.
func fpmPoolOSUser(slug string) string {
	if u, ok := systemFPMPoolOSUser[slug]; ok {
		return u
	}
	return usernameForSlug(slug)
}

// poolSlugRE is the pool slug grammar (GH #2680). Group 1 is the owning
// username, the shortest prefix that leaves a valid tail, so "<user>-php<X.Y>"
// splits at the version. An optional "-php<X.Y>" is a versioned master; an
// optional "-s<ULID>" is a dedicated per-site master (ULID lowercase, Crockford
// alphabet, which the panel writes). shortcut: a username that itself ends in
// "-s<26 ULID chars>" reads as a dedicated master of its prefix.
var poolSlugRE = regexp.MustCompile(`^([a-z_][a-z0-9_-]{0,31}?)(?:-php[0-9]+\.[0-9]+)?(?:` + agentwire.DedicatedSlugSuffixPattern + `)?$`)

// usernameForSlug returns the owning username for a pool slug. "alice",
// "alice-php8.2" and "alice-php8.2-s<ULID>" all map to "alice". A slug outside
// the grammar maps to itself, so it never matches a real username.
//
// Decision 6: a legal user named "a-s<ULID>" has no pool, but its name also
// parses as owner "a". Every ownership check must compare
// usernameForSlug(slug) == user exactly, never a prefix or glob match alone.
func usernameForSlug(slug string) string {
	if m := poolSlugRE.FindStringSubmatch(slug); m != nil {
		return m[1]
	}
	return slug
}

// dedicatedSlugSuffixRE is the "-s<ULID>" tail of a dedicated per-site master
// slug (GH #2680). baseSlug strips it, leaving the default or versioned slug.
var dedicatedSlugSuffixRE = regexp.MustCompile(agentwire.DedicatedSlugSuffixPattern + `$`)

// baseSlug returns a pool slug without its dedicated "-s<ULID>" tail.
func baseSlug(slug string) string {
	return dedicatedSlugSuffixRE.ReplaceAllString(slug, "")
}

// removePoolRuntimeDir removes a pool's runtime dir, /run/php/jabali-<slug>
// (socket, pid, phpver), which fpm-pre-start makes on each start. Left behind
// it lingers until reboot and, once the account's UID is reused, belongs to
// whoever gets that UID next. Call it once the pool's master is stopped;
// RemoveAll removes a link inside the dir rather than following it.
func removePoolRuntimeDir(slug string) {
	if !phpPoolSlugRegex.MatchString(slug) || strings.Contains(slug, "..") {
		return
	}
	root := os.Getenv("JABALI_PHP_RUN_ROOT")
	if root == "" {
		root = "/run/php"
	}
	_ = os.RemoveAll(filepath.Join(root, "jabali-"+slug))
}

// fpmRuntimeDir holds the version file fpm-pre-start writes for each slug
// (root-owned, 0444); a var so tests can point it at a temp dir.
var fpmRuntimeDir = "/run/jabali-fpm"

// removePoolPhpver removes /run/jabali-fpm/<slug>.phpver, by that exact name:
// only a regular file, never through a link.
func removePoolPhpver(slug string) {
	if !phpPoolSlugRegex.MatchString(slug) || strings.Contains(slug, "..") {
		return
	}
	path := filepath.Join(fpmRuntimeDir, slug+".phpver")
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		_ = os.Remove(path)
	}
}

// reapFPMPoolArtifacts stops+disables the slug's FPM master and removes its
// on-disk artifacts (pool.d confs, per-user fpm conf, version-pin file, and —
// for a versioned slug — its systemd drop-in dir). Best-effort: every step
// tolerates already-missing files and never returns an error, so it is safe to
// call from user.delete teardown and the orphan reaper. Mirrors the teardown in
// php.pool.remove.
func reapFPMPoolArtifacts(ctx context.Context, slug string) {
	if !phpPoolSlugRegex.MatchString(slug) || strings.Contains(slug, "..") {
		return
	}
	// A system pool's files are never removed (user.delete of an account that
	// shares its name reaches here too).
	if refuseSystemSlug(slug) != nil {
		return
	}
	// Any slug that is not the bare username owns a drop-in dir of its own.
	isVersioned := usernameForSlug(slug) != slug

	// Stop + disable the FPM master, with the sockets systemd holds for it.
	stopPoolUnits(ctx, runExec, slug)
	if os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") == "" {
		revertDedicatedUnit(ctx, slug)
	}
	removePoolRuntimeDir(slug)
	removePoolPhpver(slug)

	// pool.d confs across all installed PHP versions.
	if matches, err := filepath.Glob(filepath.Join(phpEtcRoot, "*", "fpm", "pool.d", fmt.Sprintf("jabali-%s.conf", slug))); err == nil {
		for _, path := range matches {
			_ = os.Remove(path)
		}
	}

	// Per-user fpm conf.
	fpmConfRoot := os.Getenv("JABALI_FPM_CONFIG_ROOT")
	if fpmConfRoot == "" {
		fpmConfRoot = "/etc/jabali-panel/fpm"
	}
	_ = os.Remove(filepath.Join(fpmConfRoot, slug+".conf"))

	// Version-pin file — the one fpmWorkerStatus counts (GH #686).
	_ = os.Remove(filepath.Join(userPhpverDir, slug))

	// The pool's own PHP Defense rules, if its package lifted the exec bans
	// (GH #1701).
	removePoolPHPDefense(slug)
	// Its OPcache sizing ini (GH #2466).
	removePoolOpcacheIni(slug)

	// The account's PHP error log rotation goes with its default pool: once
	// the user is gone, logrotate would reject the stanza's su line.
	if !isVersioned {
		removePHPErrorLogrotate(slug)
	}

	// A versioned slug owns its own drop-in dir; the default pool's is owned by
	// user.slice.ensure and must be left intact.
	if isVersioned {
		_ = os.RemoveAll(filepath.Join(systemdRoot(), fmt.Sprintf("jabali-fpm@%s.service.d", slug)))
		if os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") == "" {
			_ = execCommandContext(ctx, "systemctl", "daemon-reload").Run()
		}
	}
}

// reapUserFPMPools tears down every FPM pool owned by username — the default
// pool (slug == username), versioned masters ("<username>-phpX.Y") and
// dedicated per-site masters ("<username>-s<ULID>"). Each candidate must parse
// back to username exactly (decision 6).
// Called from user.delete so a deleted user leaves no orphaned pool behind
// (GH #686: the stale version-pin file otherwise inflated the PHP Manager
// "FPM workers" count).
func reapUserFPMPools(ctx context.Context, username string) {
	// A name that parses as another owner's dedicated master ("a-s<ULID>") is
	// refused: reaping it would tear down that owner's pool.
	if !agentwire.IsAccountUsername(username) || usernameForSlug(username) != username {
		return
	}
	// Default pool.
	reapFPMPoolArtifacts(ctx, username)

	// Versioned pools: discover them by their per-user fpm confs.
	fpmConfRoot := os.Getenv("JABALI_FPM_CONFIG_ROOT")
	if fpmConfRoot == "" {
		fpmConfRoot = "/etc/jabali-panel/fpm"
	}
	if matches, err := filepath.Glob(filepath.Join(fpmConfRoot, username+"-*.conf")); err == nil {
		for _, path := range matches {
			slug := strings.TrimSuffix(filepath.Base(path), ".conf")
			if usernameForSlug(slug) == username {
				reapFPMPoolArtifacts(ctx, slug)
			}
		}
	}
}

// --- Orphan reaper (php.pool.reap-orphans) ---------------------------------

// phpPoolReapOrphansParams is the input shape for php.pool.reap-orphans.
type phpPoolReapOrphansParams struct {
	// KeepUsernames is the authoritative set of usernames that still own a
	// panel account. A pool whose owner is NOT in this set is a candidate
	// orphan. REQUIRED: a nil pointer (field absent) is refused so a broken
	// caller can never trigger a mass reap.
	KeepUsernames *[]string `json:"keep_usernames"`
}

// phpPoolReapOrphansResponse is the output shape for php.pool.reap-orphans.
type phpPoolReapOrphansResponse struct {
	Reaped []string `json:"reaped"`
}

// osUserExists reports whether an OS account named username exists. A package
// var so tests can stub it. Used as a hard safety belt: even with a wrong
// keep-list, a pool whose OS user still exists is never reaped.
var osUserExists = func(username string) bool {
	_, err := lookupOSUser(username)
	return err == nil
}

// lookupOSUser is shared by lifecycle guards and best-effort per-user writers;
// tests override it to model accounts that are missing during teardown.
var lookupOSUser = user.Lookup

// maxReapPerCall bounds agent work per reap pass, mirroring the reconciler's
// 50-item policy elsewhere.
const maxReapPerCall = 50

// phpPoolReapOrphansHandler garbage-collects FPM pools left behind by a deleted
// user (GH #686). It enumerates userPhpverDir and reaps any pool whose owning
// username is (a) not in KeepUsernames, AND (b) has no surviving OS account,
// AND (c) is not a system-reserved slug (e.g. "pma"). The triple guard means a
// live tenant's pool survives even if the caller's keep-list is stale/empty.
func phpPoolReapOrphansHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p phpPoolReapOrphansParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}
	if p.KeepUsernames == nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "keep_usernames is required (a nil list would risk a mass reap)",
		}
	}
	keep := make(map[string]bool, len(*p.KeepUsernames))
	for _, u := range *p.KeepUsernames {
		keep[u] = true
	}

	entries, err := os.ReadDir(userPhpverDir)
	if err != nil {
		if os.IsNotExist(err) {
			return phpPoolReapOrphansResponse{Reaped: []string{}}, nil
		}
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to read %s: %v", userPhpverDir, err),
		}
	}

	reaped := make([]string, 0)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		slug := e.Name()
		if accountguard.IsSystemFPMSlug(slug) {
			continue
		}
		owner := usernameForSlug(slug)
		if keep[owner] {
			continue
		}
		if osUserExists(owner) { // safety belt vs a stale/empty keep-list
			continue
		}
		reapFPMPoolArtifacts(ctx, slug)
		reaped = append(reaped, slug)
		if len(reaped) >= maxReapPerCall {
			break
		}
	}
	return phpPoolReapOrphansResponse{Reaped: reaped}, nil
}

func init() {
	Default.Register("php.pool.reap-orphans", phpPoolReapOrphansHandler)
}
