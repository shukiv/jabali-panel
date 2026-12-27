package commands

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// A pool's master keeps the mount namespace it started with, and a reload does
// not change it: a pool that was running before its unit got PrivateTmp=yes
// keeps the server's /tmp until its master restarts. ConvergeFPMPrivateTmp
// restarts those masters once, at agent start.

const fpmPrivateTmpRestartTimeout = 60 * time.Second

// Seams for the tests: systemctl, readlink and the pause between restarts.
var (
	fpmPrivateTmpSystemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := execCommandContext(ctx, "systemctl", args...).CombinedOutput() //nolint:gosec // fixed verbs; slugs pass validPoolSlug
		return string(out), err
	}
	fpmReadlink        = os.Readlink
	fpmPrivateTmpPause = 500 * time.Millisecond
)

type fpmPrivateTmpUnit struct {
	slug string
	pid  int
}

// ConvergeFPMPrivateTmp restarts, one at a time, every running pool master
// that shares the host's mount namespace although its loaded unit asks for a
// private /tmp. It only ever runs `systemctl try-restart`. Run it after
// BackfillFPMSockets, in the same goroutine.
func ConvergeFPMPrivateTmp(ctx context.Context, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	out, err := fpmPrivateTmpSystemctl(ctx, "list-units", "--plain", "--no-legend", "--state=active", "--type=service", "jabali-fpm@*.service")
	if err != nil {
		log.Error("php pool private tmp: listing pools failed", "err", err)
		return
	}
	var cands []fpmPrivateTmpUnit
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || !strings.HasPrefix(f[0], "jabali-fpm@") || !strings.HasSuffix(f[0], ".service") {
			continue
		}
		slug := strings.TrimSuffix(strings.TrimPrefix(f[0], "jabali-fpm@"), ".service")
		if !validPoolSlug(slug) {
			continue
		}
		cands = append(cands, fpmPrivateTmpUnit{slug: slug})
	}

	// Each instance's own loaded unit decides; one cannot vouch for another.
	var qualified []fpmPrivateTmpUnit
	for _, c := range cands {
		props, err := fpmPrivateTmpSystemctl(ctx, "show", poolServiceUnit(c.slug), "-p", "MainPID", "-p", "PrivateTmp", "-p", "NeedDaemonReload")
		if err != nil {
			continue
		}
		kv := map[string]string{}
		for _, l := range strings.Split(props, "\n") {
			if k, v, ok := strings.Cut(l, "="); ok {
				kv[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		if kv["PrivateTmp"] != "yes" || kv["NeedDaemonReload"] != "no" {
			continue
		}
		c.pid, _ = strconv.Atoi(kv["MainPID"])
		qualified = append(qualified, c)
	}
	if len(qualified) == 0 {
		log.Info("php pool private tmp: not converging: pools not loaded with a private /tmp")
		return
	}

	host, err := fpmReadlink("/proc/1/ns/mnt")
	if err != nil {
		log.Error("php pool private tmp: cannot read the host mount namespace; pools not converged", "err", err)
		return
	}

	var restarted, failed []string
	private, noMaster, noAccount := 0, 0, 0
	for _, c := range qualified {
		if ctx.Err() != nil {
			break
		}
		if c.pid <= 0 {
			noMaster++ // idle: its next start gets the namespace
			continue
		}
		ns, err := fpmReadlink(fmt.Sprintf("/proc/%d/ns/mnt", c.pid))
		if err != nil {
			continue // master gone meanwhile
		}
		if ns != host {
			private++
			continue
		}
		if len(restarted)+len(failed) > 0 && fpmPrivateTmpPause > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(fpmPrivateTmpPause):
			}
			if ctx.Err() != nil {
				break
			}
		}
		did, err := restartPrivateTmpPool(ctx, c.slug)
		if err != nil {
			log.Error("php pool private tmp: pool not restarted", "slug", c.slug, "err", err)
			failed = append(failed, c.slug)
			continue
		}
		if !did {
			noAccount++
			continue
		}
		restarted = append(restarted, c.slug)
	}
	log.Info("php pool private tmp: converge done",
		"restarted", len(restarted), "skipped_private", private, "skipped_no_master", noMaster, "skipped_no_account", noAccount, "failed", len(failed),
		"restarted_slugs", strings.Join(restarted, ","), "failed_slugs", strings.Join(failed, ","))
}

// restartPrivateTmpPool try-restarts slug's master under the locks every pool
// write takes; a pool whose account is gone is left alone and reported as not
// restarted.
func restartPrivateTmpPool(ctx context.Context, slug string) (bool, error) {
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
		return false, nil
	}
	rctx, cancel := context.WithTimeout(ctx, fpmPrivateTmpRestartTimeout)
	defer cancel()
	if out, err := fpmPrivateTmpSystemctl(rctx, "try-restart", poolServiceUnit(slug)); err != nil {
		return false, fmt.Errorf("systemctl try-restart: %w%s", err, systemctlDetail([]byte(out)))
	}
	return true, nil
}
