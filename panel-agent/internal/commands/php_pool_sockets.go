package commands

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
)

// Pool sockets held by systemd. Every socket of a pool's master is a socket
// unit: the account socket /run/php/jabali-<slug>/fpm.sock is the template
// instance jabali-fpm@<slug>.socket (install/systemd/jabali-fpm@.socket), and
// each site socket /run/php/jabali-<slug>/s-<id>.sock is a generated unit,
// jabali-fpm-site-<slug>-<id>.socket. systemd binds them in a root:www-data
// 0750 directory (fpm-sockdir); the master, which runs as the pool's user,
// inherits them (fpm-exec, fpm-listen-fds) and binds nothing itself.
//
// The drop-in jabali-fpm@<slug>.service.d/sockets.conf lists them (Sockets=).
// Its presence is what puts a pool in this mode; the start scripts check it.
// The rule every write here keeps: each `listen =` of the pool's config on
// disk is a socket sockets.conf lists, so a master that starts or restarts
// always gets every socket its config names.

// socketsDropinName is the drop-in that lists a pool's socket units.
// fpm-pre-start, fpm-post-start and install.sh name the same file.
const socketsDropinName = "sockets.conf"

// siteSocketUnitRE is a site socket unit's file name. The pool slug is
// whatever comes before the fixed 26-character site ID, so "bob" and "bob-s"
// never match each other's units.
var siteSocketUnitRE = regexp.MustCompile(`^jabali-fpm-site-([a-z][a-z0-9_.-]{0,79})-([0-9a-hjkmnp-tv-z]{26})\.socket$`)

// siteIDRE is a site ID as it appears in socket and unit names (lower case).
var siteIDRE = regexp.MustCompile(`^[0-9a-hjkmnp-tv-z]{26}$`)

// The [Socket] settings every pool socket unit shares with
// install/systemd/jabali-fpm@.socket. See that file for why each is set.
const poolSocketSettings = `SocketUser=www-data
SocketGroup=www-data
SocketMode=0600
Backlog=511
RemoveOnStop=yes
TriggerLimitIntervalSec=10s
TriggerLimitBurst=20
`

func validPoolSlug(slug string) bool {
	return phpPoolSlugRegex.MatchString(slug) && !strings.Contains(slug, "..")
}

func poolServiceUnit(slug string) string { return "jabali-fpm@" + slug + ".service" }
func poolSocketUnit(slug string) string  { return "jabali-fpm@" + slug + ".socket" }
func siteSocketUnit(slug, id string) string {
	return "jabali-fpm-site-" + slug + "-" + id + ".socket"
}

// poolSocketPath is a pool's account socket.
func poolSocketPath(slug string) string { return "/run/php/jabali-" + slug + "/fpm.sock" }

// poolSocketsDropin is the path of a pool's sockets.conf.
func poolSocketsDropin(slug string) string {
	return filepath.Join(systemdRoot(), poolServiceUnit(slug)+".d", socketsDropinName)
}

// poolSocketMode reports whether systemd holds slug's sockets.
func poolSocketMode(slug string) bool {
	_, err := os.Lstat(poolSocketsDropin(slug))
	return err == nil
}

// buildSiteSocketUnit is the unit for one site socket of pool slug. It
// belongs to that pool only: its socket path, its Service= and its Requires=
// name slug and nothing else.
func buildSiteSocketUnit(slug, id string) string {
	return fmt.Sprintf(`# Managed by jabali (php.pool.apply): a site socket of PHP pool %[1]s.
[Unit]
Description=PHP-FPM socket of site %[2]s in jabali pool %[1]s
Requires=%[3]s
After=%[3]s

[Socket]
ListenStream=/run/php/jabali-%[1]s/s-%[2]s.sock
FileDescriptorName=s-%[2]s.sock
Service=%[4]s
%[5]s`, slug, id, poolSocketUnit(slug), poolServiceUnit(slug), poolSocketSettings)
}

// buildSocketsDropin is the sockets.conf of pool slug: its account socket
// and one unit per site ID, in order.
func buildSocketsDropin(slug string, ids []string) string {
	var b strings.Builder
	b.WriteString("# Managed by jabali (php.pool.apply): systemd holds this pool's sockets,\n")
	b.WriteString("# and its master inherits them.\n")
	b.WriteString("[Service]\n")
	b.WriteString("Sockets=" + poolSocketUnit(slug) + "\n")
	for _, id := range ids {
		b.WriteString("Sockets=" + siteSocketUnit(slug, id) + "\n")
	}
	return b.String()
}

// poolSiteSocketUnits lists the site IDs of slug's site socket units on disk,
// sorted.
func poolSiteSocketUnits(slug string) ([]string, error) {
	entries, err := os.ReadDir(systemdRoot())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list site socket units: %w", err)
	}
	var ids []string
	for _, e := range entries {
		if m := siteSocketUnitRE.FindStringSubmatch(e.Name()); m != nil && m[1] == slug {
			ids = append(ids, m[2])
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// siteIDsOfSockets returns the site IDs of the site socket paths of pool slug
// (as renderPoolSectionsEx returns them), sorted. A path that is not one of
// the pool's site sockets is an error.
func siteIDsOfSockets(slug string, sockets []string) ([]string, error) {
	dir := "/run/php/jabali-" + slug + "/"
	ids := make([]string, 0, len(sockets))
	for _, s := range sockets {
		name, inDir := strings.CutPrefix(s, dir)
		id, isSock := strings.CutSuffix(strings.TrimPrefix(name, "s-"), ".sock")
		if !inDir || !isSock || !strings.HasPrefix(name, "s-") || !siteIDRE.MatchString(id) {
			return nil, fmt.Errorf("site socket %q is not one of pool %s", s, slug)
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// poolListenSiteIDs reads the `listen =` lines of every pool config of slug
// on disk (any PHP version) and returns the site IDs they name, sorted. ok is
// false when a line names a socket that is neither the pool's account socket
// nor one of its site sockets: no socket unit can stand in for it.
func poolListenSiteIDs(slug string) (ids []string, ok bool, err error) {
	matches, err := filepath.Glob(filepath.Join(phpEtcRoot, "*", "fpm", "pool.d", "jabali-"+slug+".conf"))
	if err != nil {
		return nil, false, fmt.Errorf("find pool configs: %w", err)
	}
	seen := map[string]bool{}
	for _, path := range matches {
		lines, err := readListenLines(path)
		if err != nil {
			return nil, false, err
		}
		for _, val := range lines {
			if val == poolSocketPath(slug) {
				continue
			}
			got, err := siteIDsOfSockets(slug, []string{val})
			if err != nil {
				return nil, false, nil
			}
			seen[got[0]] = true
		}
	}
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, true, nil
}

// readListenLines returns the values of the `listen =` lines of a pool
// config.
func readListenLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read pool config: %w", err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		key, val, found := strings.Cut(sc.Text(), "=")
		if found && strings.TrimSpace(key) == "listen" {
			out = append(out, strings.TrimSpace(val))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read pool config: %w", err)
	}
	return out, nil
}

// unionIDs merges ID lists into one sorted list without duplicates.
func unionIDs(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, id := range l {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// minusIDs is a without the IDs in b.
func minusIDs(a, b []string) []string {
	drop := map[string]bool{}
	for _, id := range b {
		drop[id] = true
	}
	var out []string
	for _, id := range a {
		if !drop[id] {
			out = append(out, id)
		}
	}
	return out
}

// writePoolSocketUnits writes a unit for each site ID and the pool's
// sockets.conf listing exactly the account socket and those units. Units of
// other sites stay on disk (the caller stops and removes them). It reports
// whether a file changed, so the caller knows to reload systemd.
func writePoolSocketUnits(slug string, ids []string) (bool, error) {
	if !validPoolSlug(slug) {
		return false, fmt.Errorf("invalid pool slug %q", slug)
	}
	changed := false
	for _, id := range ids {
		if !siteIDRE.MatchString(id) {
			return changed, fmt.Errorf("invalid site id %q", id)
		}
		path := filepath.Join(systemdRoot(), siteSocketUnit(slug, id))
		content := []byte(buildSiteSocketUnit(slug, id))
		if filesMatch(path, content) {
			continue
		}
		if err := writeFileAtomically(path, content, 0o644); err != nil {
			return changed, fmt.Errorf("write %s: %w", siteSocketUnit(slug, id), err)
		}
		changed = true
	}
	dropin := poolSocketsDropin(slug)
	content := []byte(buildSocketsDropin(slug, ids))
	if !filesMatch(dropin, content) {
		if err := os.MkdirAll(filepath.Dir(dropin), 0o755); err != nil {
			return changed, fmt.Errorf("create %s: %w", filepath.Dir(dropin), err)
		}
		if err := writeFileAtomically(dropin, content, 0o644); err != nil {
			return changed, fmt.Errorf("write %s: %w", dropin, err)
		}
		changed = true
	}
	return changed, nil
}

// removeSiteSocketUnitFiles removes the unit files of the given site IDs of
// slug. A unit that is gone already is fine.
func removeSiteSocketUnitFiles(slug string, ids []string) error {
	var firstErr error
	for _, id := range ids {
		if err := os.Remove(filepath.Join(systemdRoot(), siteSocketUnit(slug, id))); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = fmt.Errorf("remove %s: %w", siteSocketUnit(slug, id), err)
		}
	}
	return firstErr
}

// skipPoolSystemctl is the test switch every pool handler honours: unit files
// are still written and removed, systemctl is not run.
func skipPoolSystemctl() bool { return os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") != "" }

// daemonReload runs systemctl daemon-reload unless pool systemctl is off.
func daemonReload(ctx context.Context) error {
	if skipPoolSystemctl() {
		return nil
	}
	if out, err := execCommandContext(ctx, "systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w%s", err, systemctlDetail(out))
	}
	return nil
}

// stopSiteSockets stops the units of the given site IDs of slug in one
// systemctl call. RemoveOnStop deletes their socket files, so nothing here
// removes a file in the socket directory by path.
func stopSiteSockets(ctx context.Context, slug string, ids []string) error {
	if len(ids) == 0 || skipPoolSystemctl() {
		return nil
	}
	args := []string{"stop"}
	for _, id := range ids {
		args = append(args, siteSocketUnit(slug, id))
	}
	if out, err := execCommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("stop site sockets of %s: %w%s", slug, err, systemctlDetail(out))
	}
	return nil
}

// poolSocketsActive reports whether the account socket and every listed site
// socket unit of slug is active. A socket that is not can't be started while
// its master runs, so the caller restarts instead of reloading.
func poolSocketsActive(ctx context.Context, slug string, ids []string) bool {
	units := []string{poolSocketUnit(slug)}
	for _, id := range ids {
		units = append(units, siteSocketUnit(slug, id))
	}
	out, _ := execCommandContext(ctx, "systemctl", append([]string{"is-active"}, units...)...).Output()
	states := strings.Fields(string(out))
	if len(states) != len(units) {
		return false
	}
	for _, s := range states {
		if s != "active" {
			return false
		}
	}
	return true
}

// resetFailedPoolSockets clears a failed state (a trigger or start limit) of
// slug's socket units, so the next start of the master starts them again.
func resetFailedPoolSockets(ctx context.Context, slug string) {
	if !poolSocketMode(slug) {
		return
	}
	args := []string{"reset-failed", poolSocketUnit(slug)}
	ids, _ := poolSiteSocketUnits(slug)
	for _, id := range ids {
		args = append(args, siteSocketUnit(slug, id))
	}
	_ = execCommandContext(ctx, "systemctl", args...).Run()
}

// stopPoolUnits stops slug's master, its account socket and its site sockets
// in one systemctl stop (traffic on a socket whose service is stopped would
// start the service again), disables the master, and removes the site socket
// units and sockets.conf. Call it before anything that keeps the master from
// starting properly, above all before the account's passwd entry goes.
// run is the caller's command runner. Best-effort; never fails.
func stopPoolUnits(ctx context.Context, run func(context.Context, string, ...string) ([]byte, []byte, error), slug string) {
	if !validPoolSlug(slug) {
		return
	}
	ids, err := poolSiteSocketUnits(slug)
	if err != nil {
		slog.WarnContext(ctx, "php pool: list site socket units", "slug", slug, "err", err)
	}
	if !skipPoolSystemctl() {
		args := []string{"stop", poolServiceUnit(slug), poolSocketUnit(slug)}
		for _, id := range ids {
			args = append(args, siteSocketUnit(slug, id))
		}
		_, _, _ = run(ctx, "systemctl", args...)
		_, _, _ = run(ctx, "systemctl", "disable", "--quiet", poolServiceUnit(slug))
	}
	removed := len(ids) > 0
	if err := removeSiteSocketUnitFiles(slug, ids); err != nil {
		slog.WarnContext(ctx, "php pool: remove site socket units", "slug", slug, "err", err)
	}
	dropin := poolSocketsDropin(slug)
	if err := os.Remove(dropin); err == nil {
		removed = true
	} else if !os.IsNotExist(err) {
		slog.WarnContext(ctx, "php pool: remove sockets.conf", "slug", slug, "err", err)
	}
	_ = os.Remove(filepath.Dir(dropin)) // only when nothing else is in it
	if removed && !skipPoolSystemctl() {
		_, _, _ = run(ctx, "systemctl", "daemon-reload")
	}
}

// fpmConfigRoot is where the per-pool master configs live.
func fpmConfigRoot() string {
	if root := os.Getenv("JABALI_FPM_CONFIG_ROOT"); root != "" {
		return root
	}
	return "/etc/jabali-panel/fpm"
}

// stripMasterPIDLine removes a `pid =` line from slug's master config. A
// pool's socket directory is root's, so its master can't write a pid file
// there; nothing reads it, and systemd tracks the master itself. A missing
// config is fine.
func stripMasterPIDLine(slug string) error {
	path := filepath.Join(fpmConfigRoot(), slug+".conf")
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read master config: %w", err)
	}
	var kept strings.Builder
	for _, l := range strings.SplitAfter(string(b), "\n") {
		if key, _, ok := strings.Cut(l, "="); ok && strings.TrimSpace(key) == "pid" {
			continue
		}
		kept.WriteString(l)
	}
	if kept.String() == string(b) {
		return nil
	}
	if err := writeFileAtomically(path, []byte(kept.String()), 0o644); err != nil {
		return fmt.Errorf("write master config: %w", err)
	}
	return nil
}

// --- Backfill: pools from before systemd held their sockets ---------------

// fpmSocketBackfillWorkers bounds how many masters the backfill restarts at
// once.
const fpmSocketBackfillWorkers = 4

// BackfillFPMSockets moves every pool whose master still binds its sockets
// itself (no sockets.conf) to socket units, once, at agent start. For each
// pinned pool but phpMyAdmin's (install.sh moves that one): the site sockets
// come from the `listen =` lines on disk, the master config loses its pid
// line, and the units and sockets.conf are written. One daemon-reload, then
// each moved master restarts, at most fpmSocketBackfillWorkers at a time. A
// pool that then fails to start stays moved, and failed; it is logged, and
// `jabali repair --diagnose` names it. Run it in a goroutine.
func BackfillFPMSockets(ctx context.Context, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	root := os.Getenv("JABALI_PHP_VER_PIN_ROOT")
	if root == "" {
		root = "/etc/jabali-panel/user-phpver"
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return // no pins yet (fresh host): nothing to move
	}
	var moved []string
	for _, e := range entries {
		slug := e.Name()
		if e.IsDir() || accountguard.IsSystemFPMSlug(slug) || !validPoolSlug(slug) || poolSocketMode(slug) {
			continue
		}
		ok, err := backfillPoolSocketUnits(slug, root)
		if err != nil {
			log.Error("php pool sockets: pool not moved to socket units", "slug", slug, "err", err)
			continue
		}
		if ok {
			moved = append(moved, slug)
		}
	}
	if len(moved) == 0 {
		return
	}
	if err := daemonReload(ctx); err != nil {
		log.Error("php pool sockets: daemon-reload after moving pools; their masters get the sockets at their next start", "pools", len(moved), "err", err)
		return
	}
	sem := make(chan struct{}, fpmSocketBackfillWorkers)
	var wg sync.WaitGroup
	for _, slug := range moved {
		wg.Add(1)
		sem <- struct{}{}
		go func(slug string) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := restartBackfilledPool(ctx, slug); err != nil {
				log.Error("php pool sockets: master did not restart with its socket units", "slug", slug, "err", err)
				return
			}
			log.Info("php pool sockets: master restarted with its socket units", "slug", slug)
		}(slug)
	}
	wg.Wait()
}

// backfillPoolSocketUnits writes slug's socket units under the same locks as
// php.pool.apply, after checking again that the account and the pin are
// there. It reports whether it moved the pool.
func backfillPoolSocketUnits(slug, pinRoot string) (bool, error) {
	owner := usernameForSlug(slug)
	userLock, err := acquireUserLifecycleLock(owner, false)
	if err != nil {
		return false, fmt.Errorf("user lifecycle lock: %w", err)
	}
	defer userLock.Close()
	lock, err := acquireLock(slug)
	if err != nil {
		return false, fmt.Errorf("pool lock: %w", err)
	}
	defer lock.Close()

	if !osUserExists(owner) {
		return false, nil // an orphan; the reaper removes it
	}
	if _, err := os.Stat(filepath.Join(pinRoot, slug)); err != nil {
		return false, nil // removed meanwhile
	}
	if poolSocketMode(slug) {
		return false, nil // an apply moved it meanwhile
	}
	ids, ok, err := poolListenSiteIDs(slug)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("a listen line of the pool config is not one of the pool's sockets")
	}
	if err := stripMasterPIDLine(slug); err != nil {
		return false, err
	}
	if _, err := writePoolSocketUnits(slug, ids); err != nil {
		return false, err
	}
	return true, nil
}

// restartBackfilledPool restarts a moved master under the same locks, unless
// the account or the pool went meanwhile (a delete stops and removes the
// pool's units first).
func restartBackfilledPool(ctx context.Context, slug string) error {
	owner := usernameForSlug(slug)
	userLock, err := acquireUserLifecycleLock(owner, false)
	if err != nil {
		return fmt.Errorf("user lifecycle lock: %w", err)
	}
	defer userLock.Close()
	lock, err := acquireLock(slug)
	if err != nil {
		return fmt.Errorf("pool lock: %w", err)
	}
	defer lock.Close()
	if !osUserExists(owner) || !poolSocketMode(slug) {
		return nil
	}
	return restartOrReloadUserFPM(ctx, slug, true)
}
