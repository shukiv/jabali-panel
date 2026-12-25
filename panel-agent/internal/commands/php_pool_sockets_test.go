package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Pool sockets held by systemd (php_pool_sockets.go): the units and the
// drop-in the agent writes, the rule that every `listen =` of a pool config on
// disk is a socket its sockets.conf lists, the restart/reload choice, the
// teardown paths and the move of existing pools.

const (
	sockSiteA = "01arz3ndektsv4rrffq69g5fav"
	sockSiteB = "01bx5zzkbkactav9wevgemmvry"
)

func TestBuildSiteSocketUnitGolden(t *testing.T) {
	want := `# Managed by jabali (php.pool.apply): a site socket of PHP pool alice-php8.2.
[Unit]
Description=PHP-FPM socket of site 01arz3ndektsv4rrffq69g5fav in jabali pool alice-php8.2
Requires=jabali-fpm@alice-php8.2.socket
After=jabali-fpm@alice-php8.2.socket

[Socket]
ListenStream=/run/php/jabali-alice-php8.2/s-01arz3ndektsv4rrffq69g5fav.sock
FileDescriptorName=s-01arz3ndektsv4rrffq69g5fav.sock
Service=jabali-fpm@alice-php8.2.service
SocketUser=www-data
SocketGroup=www-data
SocketMode=0600
Backlog=511
RemoveOnStop=yes
TriggerLimitIntervalSec=10s
TriggerLimitBurst=20
`
	if got := buildSiteSocketUnit("alice-php8.2", sockSiteA); got != want {
		t.Fatalf("site socket unit:\n%s\nwant:\n%s", got, want)
	}
}

// A site unit names its own pool and nothing else: no other pool's socket,
// service or directory.
func TestBuildSiteSocketUnitNamesOnlyItsPool(t *testing.T) {
	unit := buildSiteSocketUnit("bob", sockSiteA)
	for _, line := range strings.Split(unit, "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		switch key {
		case "Requires", "After":
			if val != "jabali-fpm@bob.socket" {
				t.Errorf("%s=%s, want jabali-fpm@bob.socket", key, val)
			}
		case "Service":
			if val != "jabali-fpm@bob.service" {
				t.Errorf("Service=%s, want jabali-fpm@bob.service", val)
			}
		case "ListenStream":
			if val != "/run/php/jabali-bob/s-"+sockSiteA+".sock" {
				t.Errorf("ListenStream=%s is not in bob's directory", val)
			}
		}
	}
}

// The site units share every [Socket] setting with the shipped template of
// the account socket.
func TestPoolSocketSettingsMatchTemplate(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "install", "systemd", "jabali-fpm@.socket"))
	if err != nil {
		t.Fatalf("read the socket template: %v", err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		lines[l] = true
	}
	for _, want := range strings.Split(strings.TrimSpace(poolSocketSettings), "\n") {
		if !lines[want] {
			t.Errorf("install/systemd/jabali-fpm@.socket lacks %q, which the site units set", want)
		}
	}
	for _, want := range []string{"SocketUser=www-data", "SocketGroup=www-data", "SocketMode=0600"} {
		if !strings.Contains(poolSocketSettings, want+"\n") {
			t.Errorf("site units lack %q", want)
		}
	}
}

func TestBuildSocketsDropinGolden(t *testing.T) {
	want := `# Managed by jabali (php.pool.apply): systemd holds this pool's sockets,
# and its master inherits them.
[Service]
Sockets=jabali-fpm@alice.socket
Sockets=jabali-fpm-site-alice-01arz3ndektsv4rrffq69g5fav.socket
Sockets=jabali-fpm-site-alice-01bx5zzkbkactav9wevgemmvry.socket
`
	if got := buildSocketsDropin("alice", []string{sockSiteA, sockSiteB}); got != want {
		t.Fatalf("sockets.conf:\n%s\nwant:\n%s", got, want)
	}
}

// Site units are found by the fixed ID tail: pool "bob" never takes "bob-s"'s
// or a dedicated master's units, nor anything that only looks like one.
func TestPoolSiteSocketUnitsParsesByIDTail(t *testing.T) {
	root := t.TempDir()
	t.Setenv("JABALI_SYSTEMD_ROOT", root)
	for _, name := range []string{
		"jabali-fpm-site-bob-" + sockSiteA + ".socket",
		"jabali-fpm-site-bob-s-" + sockSiteB + ".socket",
		"jabali-fpm-site-bob-s" + sockSiteA + "-" + sockSiteB + ".socket",
		"jabali-fpm-site-bob-" + strings.ToUpper(sockSiteB) + ".socket",
		"jabali-fpm-site-bob-" + sockSiteB + ".socket.bak",
		"jabali-fpm@bob.socket",
	} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for slug, want := range map[string][]string{
		"bob":               {sockSiteA},
		"bob-s":             {sockSiteB},
		"bob-s" + sockSiteA: {sockSiteB},
		"alice":             nil,
	} {
		got, err := poolSiteSocketUnits(slug)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("site units of %q = %v, want %v", slug, got, want)
		}
	}
}

func TestSiteIDsOfSockets(t *testing.T) {
	got, err := siteIDsOfSockets("alice", []string{
		"/run/php/jabali-alice/s-" + sockSiteB + ".sock",
		"/run/php/jabali-alice/s-" + sockSiteA + ".sock",
	})
	if err != nil || strings.Join(got, ",") != sockSiteA+","+sockSiteB {
		t.Fatalf("ids = %v, %v", got, err)
	}
	for _, bad := range []string{
		"/run/php/jabali-alice/fpm.sock",
		"/run/php/jabali-bob/s-" + sockSiteA + ".sock",
		"/run/php/jabali-alice-php8.2/s-" + sockSiteA + ".sock",
		"/run/php/jabali-alice/s-" + strings.ToUpper(sockSiteA) + ".sock",
		"/run/php/jabali-alice/s-" + sockSiteA + ".sock/x",
		"/run/php/jabali-alice/../jabali-bob/s-" + sockSiteA + ".sock",
	} {
		if _, err := siteIDsOfSockets("alice", []string{bad}); err == nil {
			t.Errorf("%s accepted as a site socket of alice", bad)
		}
	}
}

func TestPoolListenSiteIDs(t *testing.T) {
	fs := newPHPPoolApplyTestFS(t)
	fs.writePool(t, "8.4", "alice", "[a]\nlisten = /run/php/jabali-alice/fpm.sock\n[s]\nlisten = /run/php/jabali-alice/s-"+sockSiteB+".sock\n")
	fs.writePool(t, "8.6", "alice", "[a]\nlisten=/run/php/jabali-alice/s-"+sockSiteA+".sock\nlisten.owner = alice\n")
	ids, ok, err := poolListenSiteIDs("alice")
	if err != nil || !ok || strings.Join(ids, ",") != sockSiteA+","+sockSiteB {
		t.Fatalf("ids=%v ok=%v err=%v", ids, ok, err)
	}
	fs.writePool(t, "8.6", "alice", "[a]\nlisten = /run/php/jabali-bob/fpm.sock\n")
	if _, ok, err := poolListenSiteIDs("alice"); err != nil || ok {
		t.Fatalf("another pool's socket: ok=%v err=%v, want ok=false", ok, err)
	}
}

func TestStripMasterPIDLine(t *testing.T) {
	root := t.TempDir()
	t.Setenv("JABALI_FPM_CONFIG_ROOT", root)
	conf := "[global]\npid = /run/php/jabali-alice/fpm.pid\nerror_log = /var/log/php-fpm-alice.log\n  pid=/x\ninclude=/etc/php/8.4/fpm/pool.d/jabali-alice.conf\n"
	if err := os.WriteFile(filepath.Join(root, "alice.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stripMasterPIDLine("alice"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "alice.conf"))
	if want := "[global]\nerror_log = /var/log/php-fpm-alice.log\ninclude=/etc/php/8.4/fpm/pool.d/jabali-alice.conf\n"; string(b) != want {
		t.Fatalf("master config:\n%s\nwant:\n%s", b, want)
	}
	if err := stripMasterPIDLine("nobody"); err != nil {
		t.Fatalf("a missing master config: %v", err)
	}
}

// --- php.pool.apply -------------------------------------------------------

// poolSocketsHarness runs php.pool.apply for "alice" with systemctl recorded:
// at every systemctl call it checks the pool's files on disk.
type poolSocketsHarness struct {
	fs         *phpPoolApplyTestFS
	calls      []string
	violations []string
	failVerb   map[string]bool
	inactive   map[string]bool
	// onReload runs once, at the first daemon-reload.
	onReload func()
	// The pool configs' listen lines at each daemon-reload.
	reloadListens [][]string
}

func newPoolSocketsHarness(t *testing.T) *poolSocketsHarness {
	t.Helper()
	h := &poolSocketsHarness{fs: newPHPPoolApplyTestFS(t), failVerb: map[string]bool{}, inactive: map[string]bool{}}
	h.fs.setTemplate(t, "[{{.PoolName}}]\nuser = {{.User}}\nlisten = {{.SocketPath}}\n")
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	if err := os.MkdirAll(systemdRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		line := strings.TrimSpace(name + " " + strings.Join(args, " "))
		h.calls = append(h.calls, line)
		if name != "systemctl" || len(args) == 0 {
			return exec.CommandContext(ctx, "true")
		}
		if v := poolSocketsViolation("alice"); v != "" {
			h.violations = append(h.violations, line+": "+v)
		}
		if args[0] == "daemon-reload" {
			h.reloadListens = append(h.reloadListens, allListens(t, "alice"))
			if h.onReload != nil {
				h.onReload()
				h.onReload = nil
			}
		}
		if h.failVerb[args[0]] {
			return exec.CommandContext(ctx, "sh", "-c", "echo 'Job failed.' >&2; exit 1")
		}
		if args[0] == "is-active" {
			var out strings.Builder
			for _, u := range args[1:] {
				if h.inactive[u] {
					out.WriteString("failed\n")
				} else {
					out.WriteString("active\n")
				}
			}
			return exec.CommandContext(ctx, "printf", "%s", out.String())
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return h
}

func (h *poolSocketsHarness) apply(t *testing.T, version string, sites ...string) error {
	t.Helper()
	t.Setenv("JABALI_PHP_POOL_CONFIG_DIR", filepath.Join(h.fs.phpRoot, version, "fpm", "pool.d"))
	p := phpPoolApplyParams{
		Username: "alice", PHPVersion: version, PmMode: "ondemand", PmMaxChildren: 5, ProcessIdleTimeoutSeconds: 60,
	}
	for _, id := range sites {
		p.Sites = append(p.Sites, poolSite{ID: strings.ToUpper(id), Name: "site-" + id[:4] + ".example", MaxChildren: 2})
	}
	params, _ := json.Marshal(p)
	_, err := phpPoolApplyHandler(context.Background(), params)
	return err
}

// seedLegacy is a pool from before: its config listens on fpm.sock and the
// given sites, its master config has a pid line, no socket units.
func (h *poolSocketsHarness) seedLegacy(t *testing.T, version string, sites ...string) {
	t.Helper()
	conf := "[jabali-alice]\nlisten = /run/php/jabali-alice/fpm.sock\n"
	for _, id := range sites {
		conf += "[s-" + id + "]\nlisten = /run/php/jabali-alice/s-" + id + ".sock\n"
	}
	h.fs.writePool(t, version, "alice", conf)
	if err := os.MkdirAll(filepath.Join(h.fs.root, "fpm"), 0o755); err != nil {
		t.Fatal(err)
	}
	master := fmt.Sprintf("[global]\npid = /run/php/jabali-alice/fpm.pid\nerror_log = /var/log/php-fpm-alice.log\ninclude=%s\n", h.fs.poolPath(version, "alice"))
	if err := os.WriteFile(filepath.Join(h.fs.root, "fpm", "alice.conf"), []byte(master), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeVersionPinFile("alice", version); err != nil {
		t.Fatal(err)
	}
}

// seedSocketMode is a pool on socket units holding the given sites.
func (h *poolSocketsHarness) seedSocketMode(t *testing.T, version string, sites ...string) {
	t.Helper()
	h.seedLegacy(t, version, sites...)
	if err := stripMasterPIDLine("alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := writePoolSocketUnits("alice", sites); err != nil {
		t.Fatal(err)
	}
}

// poolSocketsViolation checks slug's files on disk: with sockets.conf, every
// listen line of every pool config of slug must be a socket it lists, every
// site unit it lists must exist, and the master config must have no pid line.
func poolSocketsViolation(slug string) string {
	b, err := os.ReadFile(poolSocketsDropin(slug))
	if err != nil {
		return "" // not on socket units (yet)
	}
	listed := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		unit, ok := strings.CutPrefix(l, "Sockets=")
		if !ok {
			continue
		}
		if unit == poolSocketUnit(slug) {
			listed[poolSocketPath(slug)] = true
			continue
		}
		m := siteSocketUnitRE.FindStringSubmatch(unit)
		if m == nil || m[1] != slug {
			return "sockets.conf lists " + unit
		}
		if _, err := os.Stat(filepath.Join(systemdRoot(), unit)); err != nil {
			return "sockets.conf lists " + unit + ", which is not on disk"
		}
		listed["/run/php/jabali-"+slug+"/s-"+m[2]+".sock"] = true
	}
	matches, _ := filepath.Glob(filepath.Join(phpEtcRoot, "*", "fpm", "pool.d", "jabali-"+slug+".conf"))
	for _, path := range matches {
		lines, _ := readListenLines(path)
		for _, l := range lines {
			if !listed[l] {
				return path + " listens on " + l + ", which sockets.conf does not list"
			}
		}
	}
	if conf, err := os.ReadFile(filepath.Join(fpmConfigRoot(), slug+".conf")); err == nil {
		for _, l := range strings.Split(string(conf), "\n") {
			if key, _, ok := strings.Cut(l, "="); ok && strings.TrimSpace(key) == "pid" {
				return "the master config has a pid line"
			}
		}
	}
	return ""
}

func allListens(t *testing.T, slug string) []string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(phpEtcRoot, "*", "fpm", "pool.d", "jabali-"+slug+".conf"))
	var out []string
	for _, path := range matches {
		lines, err := readListenLines(path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, lines...)
	}
	return out
}

func (h *poolSocketsHarness) index(prefix string) int {
	for i, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func (h *poolSocketsHarness) count(prefix string) int {
	n := 0
	for _, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func siteUnitPath(id string) string { return filepath.Join(systemdRoot(), siteSocketUnit("alice", id)) }

func assertSocketsConf(t *testing.T, ids ...string) {
	t.Helper()
	b, err := os.ReadFile(poolSocketsDropin("alice"))
	if err != nil {
		t.Fatalf("sockets.conf: %v", err)
	}
	if want := buildSocketsDropin("alice", ids); string(b) != want {
		t.Fatalf("sockets.conf:\n%s\nwant:\n%s", b, want)
	}
}

// A pool from before moves to socket units: its units and sockets.conf are
// written and systemd reloaded BEFORE its config changes, its pid line goes,
// its master restarts, and a site that left the pool loses its socket only
// after the restart.
func TestPoolApplyMovesPoolToSocketUnits(t *testing.T) {
	h := newPoolSocketsHarness(t)
	h.seedLegacy(t, "8.4", sockSiteA)

	if err := h.apply(t, "8.4", sockSiteB); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(h.violations) > 0 {
		t.Fatalf("pool files broke the socket rule at: %q", h.violations)
	}
	assertSocketsConf(t, sockSiteB)
	if _, err := os.Stat(siteUnitPath(sockSiteB)); err != nil {
		t.Errorf("the new site's unit is missing: %v", err)
	}
	if _, err := os.Stat(siteUnitPath(sockSiteA)); !os.IsNotExist(err) {
		t.Errorf("the unit of the site that left is still on disk: %v", err)
	}
	if v := poolSocketsViolation("alice"); v != "" {
		t.Errorf("after the apply: %s", v)
	}

	reload1 := h.index("systemctl daemon-reload")
	restart := h.index("systemctl restart jabali-fpm@alice.service")
	stopA := h.index("systemctl stop " + siteSocketUnit("alice", sockSiteA))
	if reload1 < 0 || restart < 0 || stopA < 0 {
		t.Fatalf("want daemon-reload, restart and the stop of the old site's socket; calls=%q", h.calls)
	}
	if !(reload1 < restart && restart < stopA) {
		t.Fatalf("order: daemon-reload=%d restart=%d stop=%d; calls=%q", reload1, restart, stopA, h.calls)
	}
	if h.index("systemctl reload ") >= 0 {
		t.Errorf("a pool that just moved must restart, not reload: %q", h.calls)
	}
	last := -1
	for i, c := range h.calls {
		if c == "systemctl daemon-reload" {
			last = i
		}
	}
	if last < stopA {
		t.Errorf("no daemon-reload after the old site's unit went: %q", h.calls)
	}
	// At the first daemon-reload the pool config on disk was still the old
	// one: the units came first.
	if len(h.reloadListens) == 0 || !strings.Contains(strings.Join(h.reloadListens[0], " "), "s-"+sockSiteA+".sock") {
		t.Errorf("the pool config changed before the socket units were in place: %v", h.reloadListens)
	}
	reset := h.index("systemctl reset-failed jabali-fpm@alice.socket")
	if reset < 0 || reset > restart {
		t.Errorf("the pool's socket units are not cleared of a failed state before the restart: %q", h.calls)
	}
}

func TestPoolApplyRestartOrReload(t *testing.T) {
	cases := []struct {
		name     string
		seed     func(h *poolSocketsHarness, t *testing.T)
		version  string
		sites    []string
		inactive []string
		restart  bool
		stopped  []string
	}{
		{name: "same sites reloads", seed: func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.4", sockSiteA) },
			version: "8.4", sites: []string{sockSiteA}},
		{name: "site added restarts", seed: func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.4", sockSiteA) },
			version: "8.4", sites: []string{sockSiteA, sockSiteB}, restart: true},
		{name: "site removed reloads then stops", seed: func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.4", sockSiteA, sockSiteB) },
			version: "8.4", sites: []string{sockSiteA}, stopped: []string{sockSiteB}},
		{name: "version change restarts", seed: func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.6", sockSiteA) },
			version: "8.4", sites: []string{sockSiteA}, restart: true},
		{name: "inactive site socket restarts", seed: func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.4", sockSiteA) },
			version: "8.4", sites: []string{sockSiteA}, inactive: []string{siteSocketUnit("alice", sockSiteA)}, restart: true},
		{name: "inactive account socket restarts", seed: func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.4") },
			version: "8.4", inactive: []string{"jabali-fpm@alice.socket"}, restart: true},
		{name: "legacy pool restarts", seed: func(h *poolSocketsHarness, t *testing.T) { h.seedLegacy(t, "8.4") },
			version: "8.4", restart: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newPoolSocketsHarness(t)
			tc.seed(h, t)
			for _, u := range tc.inactive {
				h.inactive[u] = true
			}
			if err := h.apply(t, tc.version, tc.sites...); err != nil {
				t.Fatalf("apply: %v", err)
			}
			restarted := h.index("systemctl restart jabali-fpm@alice.service") >= 0
			reloaded := h.index("systemctl reload jabali-fpm@alice.service") >= 0
			if restarted != tc.restart || reloaded == tc.restart {
				t.Fatalf("restart=%v reload=%v, want restart=%v; calls=%q", restarted, reloaded, tc.restart, h.calls)
			}
			assertSocketsConf(t, tc.sites...)
			for _, id := range tc.stopped {
				stop := h.index("systemctl stop " + siteSocketUnit("alice", id))
				signal := h.index("systemctl reload jabali-fpm@alice.service")
				if stop < 0 || stop < signal {
					t.Errorf("the socket of site %s must stop after the reload; calls=%q", id, h.calls)
				}
				if _, err := os.Stat(siteUnitPath(id)); !os.IsNotExist(err) {
					t.Errorf("the unit of site %s is still on disk", id)
				}
			}
			if len(h.violations) > 0 {
				t.Fatalf("pool files broke the socket rule at: %q", h.violations)
			}
		})
	}
}

// A failure at any step after sockets.conf is written leaves the rule intact
// on disk: whatever config the master would start with, sockets.conf lists
// every socket it names.
func TestPoolApplyFailureKeepsSocketsRule(t *testing.T) {
	blockWith := func(t *testing.T, path string) {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(path, "keep"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name    string
		seed    func(h *poolSocketsHarness, t *testing.T)
		version string
		inject  func(h *poolSocketsHarness, t *testing.T)
		wantErr bool
	}{
		{name: "daemon-reload fails",
			seed:    func(h *poolSocketsHarness, t *testing.T) { h.seedLegacy(t, "8.4", sockSiteA) },
			version: "8.4",
			inject:  func(h *poolSocketsHarness, t *testing.T) { h.failVerb["daemon-reload"] = true },
			wantErr: true},
		{name: "pool config write fails",
			seed:    func(h *poolSocketsHarness, t *testing.T) { h.seedLegacy(t, "8.6", sockSiteA) },
			version: "8.4",
			// Blocked once sockets.conf is in place, so the config write is
			// what fails.
			inject: func(h *poolSocketsHarness, t *testing.T) {
				h.onReload = func() { blockWith(t, h.fs.poolPath("8.4", "alice")) }
			},
			wantErr: true},
		{name: "master config write fails",
			seed:    func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.4", sockSiteA) },
			version: "8.4",
			inject:  func(h *poolSocketsHarness, t *testing.T) { blockWith(t, filepath.Join(h.fs.root, "fpm", "alice.conf")) },
			wantErr: true},
		{name: "restart fails",
			seed:    func(h *poolSocketsHarness, t *testing.T) { h.seedLegacy(t, "8.4", sockSiteA) },
			version: "8.4",
			inject:  func(h *poolSocketsHarness, t *testing.T) { h.failVerb["restart"] = true },
			wantErr: true},
		{name: "stopping the old site's socket fails",
			seed:    func(h *poolSocketsHarness, t *testing.T) { h.seedSocketMode(t, "8.4", sockSiteA) },
			version: "8.4",
			inject:  func(h *poolSocketsHarness, t *testing.T) { h.failVerb["stop"] = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newPoolSocketsHarness(t)
			tc.seed(h, t)
			tc.inject(h, t)
			// Site A leaves the pool and site B joins it in the same apply.
			err := h.apply(t, tc.version, sockSiteB)
			if (err != nil) != tc.wantErr {
				t.Fatalf("apply err = %v, want error %v", err, tc.wantErr)
			}
			if len(h.violations) > 0 {
				t.Fatalf("pool files broke the socket rule at: %q", h.violations)
			}
			if v := poolSocketsViolation("alice"); v != "" {
				t.Fatalf("after the failure: %s", v)
			}
			if !poolSocketMode("alice") {
				t.Fatal("no sockets.conf after the failure")
			}
		})
	}
}

// --- Teardown -------------------------------------------------------------

func seedPoolUnits(t *testing.T, slug string, ids ...string) {
	t.Helper()
	if err := os.MkdirAll(systemdRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writePoolSocketUnits(slug, ids); err != nil {
		t.Fatal(err)
	}
}

func recordCommands(t *testing.T) *[]string {
	t.Helper()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	var calls []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return &calls
}

func indexOfLine(calls []string, want string) int {
	for i, c := range calls {
		if c == want {
			return i
		}
	}
	return -1
}

func assertPoolUnitsGone(t *testing.T, slug string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := os.Stat(filepath.Join(systemdRoot(), siteSocketUnit(slug, id))); !os.IsNotExist(err) {
			t.Errorf("site unit %s of %s is still on disk", id, slug)
		}
	}
	if poolSocketMode(slug) {
		t.Errorf("sockets.conf of %s is still on disk", slug)
	}
}

func TestStopPoolUnitsStopsEverySocketInOneCall(t *testing.T) {
	t.Setenv("JABALI_SYSTEMD_ROOT", t.TempDir())
	seedPoolUnits(t, "bob", sockSiteA, sockSiteB)
	seedPoolUnits(t, "bob-s", sockSiteA)
	calls := recordCommands(t)

	stopPoolUnits(context.Background(), runExec, "bob")

	want := "systemctl stop jabali-fpm@bob.service jabali-fpm@bob.socket " +
		siteSocketUnit("bob", sockSiteA) + " " + siteSocketUnit("bob", sockSiteB)
	stop := indexOfLine(*calls, want)
	disable := indexOfLine(*calls, "systemctl disable --quiet jabali-fpm@bob.service")
	reload := indexOfLine(*calls, "systemctl daemon-reload")
	if stop < 0 || disable < stop || reload < disable {
		t.Fatalf("want one stop of the master and all its sockets, then disable, then daemon-reload; calls=%q", *calls)
	}
	assertPoolUnitsGone(t, "bob", sockSiteA, sockSiteB)
	if !poolSocketMode("bob-s") {
		t.Error("another pool's sockets.conf was removed")
	}
	if _, err := os.Stat(filepath.Join(systemdRoot(), siteSocketUnit("bob-s", sockSiteA))); err != nil {
		t.Errorf("another pool's site unit was removed: %v", err)
	}
}

func TestPoolRemoveStopsSocketsBeforeFilesGo(t *testing.T) {
	newPHPPoolApplyTestFS(t)
	t.Setenv("JABALI_PHP_RUN_ROOT", t.TempDir())
	seedPoolUnits(t, "alice", sockSiteA)
	if err := os.MkdirAll(fpmConfigRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fpmConfigRoot(), "alice.conf"), []byte("[global]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeVersionPinFile("alice", "8.4"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	var calls []string
	filesAtStop := false
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		line := strings.TrimSpace(name + " " + strings.Join(args, " "))
		calls = append(calls, line)
		if strings.HasPrefix(line, "systemctl stop jabali-fpm@alice.service") {
			_, err := os.Stat(filepath.Join(fpmConfigRoot(), "alice.conf"))
			pin, _ := readVersionPinFile("alice")
			filesAtStop = err == nil && pin == "8.4"
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })

	raw, _ := json.Marshal(phpPoolRemoveParams{Username: "alice"})
	if _, err := phpPoolRemoveHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if indexOfLine(calls, "systemctl stop jabali-fpm@alice.service jabali-fpm@alice.socket "+siteSocketUnit("alice", sockSiteA)) < 0 {
		t.Fatalf("php.pool.remove did not stop the master with its sockets; calls=%q", calls)
	}
	if !filesAtStop {
		t.Error("php.pool.remove removed the pool's files before it stopped its master and sockets")
	}
	assertPoolUnitsGone(t, "alice", sockSiteA)
}

func TestReapStopsPoolSockets(t *testing.T) {
	newDedHarness(t)
	teardownEnv(t)
	t.Setenv("JABALI_SYSTEMD_ROOT", t.TempDir())
	seedPoolUnits(t, dedTestSlug, sockSiteA)
	calls := recordCommands(t)
	reapFPMPoolArtifacts(context.Background(), dedTestSlug)
	want := "systemctl stop jabali-fpm@" + dedTestSlug + ".service jabali-fpm@" + dedTestSlug + ".socket " + siteSocketUnit(dedTestSlug, sockSiteA)
	if indexOfLine(*calls, want) < 0 {
		t.Fatalf("the reaper did not stop the master with its sockets; calls=%q", *calls)
	}
	assertPoolUnitsGone(t, dedTestSlug, sockSiteA)
}

func TestUserSliceRemoveStopsPoolSockets(t *testing.T) {
	t.Setenv("JABALI_SYSTEMD_ROOT", t.TempDir())
	seedPoolUnits(t, "carol", sockSiteA)
	calls := recordCommands(t)
	raw, _ := json.Marshal(map[string]string{"username": "carol"})
	if _, err := userSliceRemoveHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	stop := indexOfLine(*calls, "systemctl stop jabali-fpm@carol.service jabali-fpm@carol.socket "+siteSocketUnit("carol", sockSiteA))
	slice := indexOfLine(*calls, "systemctl stop jabali-user-carol.slice")
	if stop < 0 || slice < 0 || stop > slice {
		t.Fatalf("want the master and its sockets stopped before the slice; calls=%q", *calls)
	}
	assertPoolUnitsGone(t, "carol", sockSiteA)
}

// The account's pool sockets stop before userdel removes its passwd entry:
// traffic on a socket still listening would start a master for an account
// that is gone.
func TestUserDeleteStopsPoolSocketsBeforeUserdel(t *testing.T) {
	prevExec, prevRoot, prevLookup, prevDefs := execCommandContext, systemdRoot, currentOwnedUID, loginDefsPath
	prevPhpver, prevRules, prevEtc, prevLocks, prevMal := userPhpverDir, phpDefensePoolRulesDir, phpEtcRoot, poolApplyLockDir, malRestoreRoot
	root := t.TempDir()
	t.Setenv("JABALI_FPM_CONFIG_ROOT", root)
	t.Setenv("JABALI_SYSTEMD_ROOT", root)
	t.Setenv("JABALI_PHP_RUN_ROOT", root+"/runtime")
	t.Setenv("JABALI_PHP_VER_PIN_ROOT", root+"/pins")
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	userPhpverDir, phpDefensePoolRulesDir, phpEtcRoot = root, root, root
	poolApplyLockDir = root
	malRestoreRoot = filepath.Join(root, "restore")
	loginDefsPath = root + "/login.defs"
	currentOwnedUID = func(context.Context, string) (uint32, error) { return 1001, nil }
	systemdRoot = func() string { return root }
	var calls []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() {
		execCommandContext, systemdRoot, currentOwnedUID, loginDefsPath = prevExec, prevRoot, prevLookup, prevDefs
		userPhpverDir, phpDefensePoolRulesDir, phpEtcRoot, poolApplyLockDir, malRestoreRoot = prevPhpver, prevRules, prevEtc, prevLocks, prevMal
	})
	// The default pool and a versioned one (found by its master config).
	seedPoolUnits(t, "alice", sockSiteA)
	seedPoolUnits(t, "alice-php8.2", sockSiteB)
	if err := os.WriteFile(filepath.Join(root, "alice-php8.2.conf"), []byte("[global]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	params, _ := json.Marshal(userDeleteParams{Username: "alice", RemoveHome: true, ExpectedUID: uint32Ptr(1001)})
	if _, err := userDeleteHandler(context.Background(), params); err != nil {
		t.Fatalf("user.delete: %v", err)
	}
	userdel := -1
	for i, c := range calls {
		if strings.HasPrefix(c, "userdel ") {
			userdel = i
			break
		}
	}
	for slug, id := range map[string]string{"alice": sockSiteA, "alice-php8.2": sockSiteB} {
		stop := indexOfLine(calls, "systemctl stop jabali-fpm@"+slug+".service jabali-fpm@"+slug+".socket "+siteSocketUnit(slug, id))
		if stop < 0 || userdel < 0 || stop > userdel {
			t.Errorf("%s's master and sockets must stop before userdel: stop=%d userdel=%d calls=%q", slug, stop, userdel, calls)
		}
		assertPoolUnitsGone(t, slug, id)
	}
}

// --- Backfill -------------------------------------------------------------

func TestBackfillFPMSocketsMovesPinnedPools(t *testing.T) {
	h := newPoolSocketsHarness(t)
	h.seedLegacy(t, "8.4", sockSiteA)
	// Pins the backfill must leave alone: phpMyAdmin's pool (install.sh moves
	// it), a pool already on socket units, a pool of an account that is gone,
	// and a pool whose config listens elsewhere.
	pins := os.Getenv("JABALI_PHP_VER_PIN_ROOT")
	for _, slug := range []string{"pma", "alice-php8.6", "bob", "alice-php8.2"} {
		if err := os.WriteFile(filepath.Join(pins, slug), []byte("8.4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seedPoolUnits(t, "alice-php8.6")
	h.fs.writePool(t, "8.4", "alice-php8.2", "[x]\nlisten = /home/alice/fpm.sock\n")
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))

	BackfillFPMSockets(context.Background(), log)

	assertSocketsConf(t, sockSiteA)
	if v := poolSocketsViolation("alice"); v != "" {
		t.Errorf("alice after the backfill: %s", v)
	}
	if h.count("systemctl daemon-reload") != 1 {
		t.Errorf("want one daemon-reload for all moved pools; calls=%q", h.calls)
	}
	reload := h.index("systemctl daemon-reload")
	restart := h.index("systemctl restart jabali-fpm@alice.service")
	if restart < 0 || restart < reload {
		t.Errorf("the moved master must restart after the daemon-reload; calls=%q", h.calls)
	}
	for _, slug := range []string{"pma", "alice-php8.6", "bob", "alice-php8.2"} {
		if h.index("systemctl restart jabali-fpm@"+slug+".service") >= 0 {
			t.Errorf("%s was restarted", slug)
		}
	}
	for _, slug := range []string{"pma", "bob", "alice-php8.2"} {
		if poolSocketMode(slug) {
			t.Errorf("%s was moved to socket units", slug)
		}
	}
	if !strings.Contains(logBuf.String(), "alice-php8.2") {
		t.Errorf("a pool that could not move is not logged:\n%s", logBuf.String())
	}
}

// A moved master that fails to start stays moved, and it is logged.
func TestBackfillFPMSocketsFailedRestartStaysMoved(t *testing.T) {
	h := newPoolSocketsHarness(t)
	h.seedLegacy(t, "8.4")
	h.failVerb["restart"] = true
	var logBuf bytes.Buffer
	BackfillFPMSockets(context.Background(), slog.New(slog.NewTextHandler(&logBuf, nil)))
	if !poolSocketMode("alice") {
		t.Fatal("a pool whose master failed to restart was moved back")
	}
	if !strings.Contains(logBuf.String(), "level=ERROR") || !strings.Contains(logBuf.String(), "slug=alice") {
		t.Errorf("the failed restart is not logged as an error:\n%s", logBuf.String())
	}
}
