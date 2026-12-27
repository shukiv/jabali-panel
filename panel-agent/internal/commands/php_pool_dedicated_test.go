package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const dedTestSlug = "alice-s01m8vp1fn0hdymv0hq2j5p7bq0"

// dedHarness points systemdRoot, the cgroup parent and the pin dir at temp
// dirs and records every systemctl call.
type dedHarness struct {
	sysDir, cgroupDir, rtDir string
	calls                    *[][]string
}

func newDedHarness(t *testing.T) dedHarness {
	t.Helper()
	h := dedHarness{sysDir: t.TempDir(), cgroupDir: t.TempDir(), rtDir: t.TempDir()}
	oldRoot, oldCG, oldPins, oldRT := systemdRoot, limitsCgroupParent, userPhpverDir, systemdRuntimeControlRoot
	systemdRoot = func() string { return h.sysDir }
	systemdRuntimeControlRoot = func() string { return h.rtDir }
	limitsCgroupParent = h.cgroupDir
	userPhpverDir = t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	h.calls = stubRunCmd(t)
	t.Cleanup(func() {
		systemdRoot, limitsCgroupParent, userPhpverDir, systemdRuntimeControlRoot = oldRoot, oldCG, oldPins, oldRT
	})
	return h
}

// live creates the running unit's cgroup with cpu.max set to cpuMax.
func (h dedHarness) live(t *testing.T, user, slug, cpuMax string) {
	t.Helper()
	dir := filepath.Join(h.cgroupDir, "jabali-user-"+user+".slice", "jabali-fpm@"+slug+".service")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.max"), []byte(cpuMax+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func cpuParams(user, slug string, pct uint32) json.RawMessage {
	raw, _ := json.Marshal(phpPoolCPUParams{Username: user, Masters: []phpPoolCPUMaster{{Slug: slug, CPUQuotaPercent: pct}}})
	return raw
}

func wantInvalid(t *testing.T, err error) {
	t.Helper()
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != agentwire.CodeInvalidArgument {
		t.Fatalf("want InvalidArgument, got %v", err)
	}
}

func TestPhpPoolCPU_WritesDropInAndReloadsOnce(t *testing.T) {
	h := newDedHarness(t)
	if _, err := phpPoolCPUHandler(context.Background(), cpuParams("alice", dedTestSlug, 50)); err != nil {
		t.Fatalf("handler: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(h.sysDir, "jabali-fpm@"+dedTestSlug+".service.d", "cpu.conf"))
	if err != nil {
		t.Fatalf("cpu.conf not written: %v", err)
	}
	if want := "[Service]\nCPUQuota=50%\n"; string(b) != want {
		t.Fatalf("cpu.conf = %q, want %q", b, want)
	}
	if n := countCall(*h.calls, "daemon-reload"); n != 1 {
		t.Fatalf("daemon-reload calls = %d, want 1", n)
	}

	// Same cap again: no write, no reload.
	*h.calls = nil
	if _, err := phpPoolCPUHandler(context.Background(), cpuParams("alice", dedTestSlug, 50)); err != nil {
		t.Fatal(err)
	}
	if len(*h.calls) != 0 {
		t.Fatalf("idempotent call ran systemctl: %v", *h.calls)
	}
}

func TestPhpPoolCPU_LiveUnitGetsSetProperty(t *testing.T) {
	h := newDedHarness(t)
	h.live(t, "alice", dedTestSlug, "50000 100000") // running at 50%
	resp, err := phpPoolCPUHandler(context.Background(), cpuParams("alice", dedTestSlug, 25))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if n := countCall(*h.calls, "set-property"); n != 1 {
		t.Fatalf("set-property calls = %d, want 1 (a daemon-reload alone does not change a running unit)", n)
	}
	if got := resp.(phpPoolCPUResponse).Live; len(got) != 1 {
		t.Fatalf("live = %v, want the slug", got)
	}
	// Already matching: no set-property.
	h.live(t, "alice", dedTestSlug, "25000 100000")
	*h.calls = nil
	if _, err := phpPoolCPUHandler(context.Background(), cpuParams("alice", dedTestSlug, 25)); err != nil {
		t.Fatal(err)
	}
	if n := countCall(*h.calls, "set-property"); n != 0 {
		t.Fatalf("set-property ran for a unit already at its cap")
	}
}

func TestPhpPoolCPU_RejectsBadInput(t *testing.T) {
	newDedHarness(t)
	cases := map[string][]byte{
		"plain user slug, not dedicated": cpuParams("alice", "alice", 50),
		"another user's master":          cpuParams("alice", "bob-s01m8vp1fn0hdymv0hq2j5p7bq0", 50),
		"prefix-sharing user's master":   cpuParams("alice", "alicex-s01m8vp1fn0hdymv0hq2j5p7bq0", 50),
		"cap zero":                       cpuParams("alice", dedTestSlug, 0),
		"cap above the maximum":          cpuParams("alice", dedTestSlug, 10001),
		"bad username":                   cpuParams("Alice", dedTestSlug, 50),
		"path traversal in slug":         cpuParams("alice", "../alice-s01m8vp1fn0hdymv0hq2j5p7bq0", 50),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := phpPoolCPUHandler(context.Background(), raw)
			wantInvalid(t, err)
		})
	}
}

func TestPhpPoolDedicatedList_OnlyDedicatedMasters(t *testing.T) {
	newDedHarness(t)
	for _, name := range []string{"alice", "alice-php8.4", dedTestSlug, "alice-php8.4-s01m8vp1fn0hdymv0hq2j5p7bq0", "bob-s01m8vp1fn0hdymv0hq2j5p7bq0"} {
		if err := os.WriteFile(filepath.Join(userPhpverDir, name), []byte("8.4"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := phpPoolDedicatedListHandler(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(phpPoolDedicatedListResponse).Masters
	want := []phpPoolDedicatedEntry{
		{Slug: "alice-php8.4-s01m8vp1fn0hdymv0hq2j5p7bq0", Username: "alice", Active: true},
		{Slug: dedTestSlug, Username: "alice", Active: true},
		{Slug: "bob-s01m8vp1fn0hdymv0hq2j5p7bq0", Username: "bob", Active: true},
	}
	if len(got) != len(want) {
		t.Fatalf("list = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func countCall(calls [][]string, verb string) int {
	n := 0
	for _, c := range calls {
		for _, a := range c {
			if a == verb {
				n++
				break
			}
		}
	}
	return n
}

// Enable runs php.pool.cpu, then php.pool.apply (which writes slice.conf). Each
// must leave the other's drop-in in place, whichever runs last.
func TestDedicatedDropinsSurviveEachOther(t *testing.T) {
	h := newDedHarness(t)
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	dir := filepath.Join(h.sysDir, "jabali-fpm@"+dedTestSlug+".service.d")
	if _, err := phpPoolCPUHandler(context.Background(), cpuParams("alice", dedTestSlug, 50)); err != nil {
		t.Fatal(err)
	}
	if err := ensureVersionedFPMDropin(context.Background(), dedTestSlug, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := phpPoolCPUHandler(context.Background(), cpuParams("alice", dedTestSlug, 30)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"cpu.conf", "slice.conf"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s did not survive: %v", f, err)
		}
	}
}

// stubExec records every command the teardown paths start (execCommandContext).
func stubExec(t *testing.T) *[][]string {
	t.Helper()
	var calls [][]string
	prev := execCommandContext
	execCommandContext = func(_ context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, args...))
		return exec.Command("true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	return &calls
}

// indexOfCall returns the position of the exact command want, or -1.
func indexOfCall(calls [][]string, want ...string) int {
	for i, c := range calls {
		if strings.Join(c, " ") == strings.Join(want, " ") {
			return i
		}
	}
	return -1
}

func teardownEnv(t *testing.T) {
	t.Helper()
	t.Setenv("JABALI_FPM_CONFIG_ROOT", t.TempDir())
	t.Setenv("JABALI_PHP_VER_PIN_ROOT", t.TempDir())
	t.Setenv("JABALI_PHP_RUN_ROOT", t.TempDir())
}

// Finding B: teardown of a dedicated slug reverts its unit after the stop, so a
// runtime CPU override (systemctl set-property --runtime) does not outlive it.
func TestRemoveRevertsDedicatedMasterAfterStop(t *testing.T) {
	newDedHarness(t)
	calls := stubExec(t)
	teardownEnv(t)
	raw, _ := json.Marshal(phpPoolRemoveParams{Username: "alice", Slug: dedTestSlug})
	if _, err := phpPoolRemoveHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	assertRevertAfterStop(t, *calls)
}

func TestReapRevertsDedicatedMasterAfterStop(t *testing.T) {
	newDedHarness(t)
	calls := stubExec(t)
	teardownEnv(t)
	reapFPMPoolArtifacts(context.Background(), dedTestSlug)
	assertRevertAfterStop(t, *calls)
}

func assertRevertAfterStop(t *testing.T, calls [][]string) {
	t.Helper()
	unit := "jabali-fpm@" + dedTestSlug + ".service"
	// The master stops together with its sockets, in one call.
	stop := indexOfCall(calls, "systemctl", "stop", unit, "jabali-fpm@"+dedTestSlug+".socket")
	revert := indexOfCall(calls, "systemctl", "revert", unit)
	if revert < 0 {
		t.Fatalf("no systemctl revert for the dedicated master; calls=%v", calls)
	}
	if stop < 0 || stop > revert {
		t.Fatalf("revert must come after stop; stop=%d revert=%d", stop, revert)
	}
}

// The default pool's unit owns a /etc drop-in (slice.conf) that revert would
// delete, so only dedicated slugs are reverted.
func TestRemoveDoesNotRevertDefaultPool(t *testing.T) {
	newDedHarness(t)
	calls := stubExec(t)
	teardownEnv(t)
	raw, _ := json.Marshal(phpPoolRemoveParams{Username: "alice"})
	if _, err := phpPoolRemoveHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if n := countCall(*calls, "revert"); n != 0 {
		t.Fatalf("default pool reverted %d times; its drop-ins must stay", n)
	}
}

// A stopped unit with a runtime cap is cleared by php.pool.cpu before it
// starts, and the unit is reloaded, so the cpu.conf cap is what it starts with.
func TestPhpPoolCPUStoppedUnitClearsRuntimeCap(t *testing.T) {
	h := newDedHarness(t)
	rtUnit := filepath.Join(h.rtDir, "jabali-fpm@"+dedTestSlug+".service.d")
	if err := os.MkdirAll(rtUnit, 0o755); err != nil {
		t.Fatal(err)
	}
	prev := runCmd
	var calls [][]string
	runCmd = func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "is-active" {
			return nil, nil, errors.New("exit status 3: inactive")
		}
		return nil, nil, nil
	}
	t.Cleanup(func() { runCmd = prev })
	if _, err := phpPoolCPUHandler(context.Background(), cpuParams("alice", dedTestSlug, 50)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rtUnit); !os.IsNotExist(err) {
		t.Fatalf("runtime cap dir survived a stopped unit's cpu call: %v", err)
	}
	if n := countCall(calls, "daemon-reload"); n != 1 {
		t.Fatalf("daemon-reload calls = %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(h.sysDir, "jabali-fpm@"+dedTestSlug+".service.d", "cpu.conf")); err != nil {
		t.Fatalf("cpu.conf must stay: %v", err)
	}
}

// Finding C: a master whose unit is not running is listed inactive, even though
// its socket file is still there.
func TestPhpPoolDedicatedList_ReportsInactiveMaster(t *testing.T) {
	newDedHarness(t)
	if err := os.WriteFile(filepath.Join(userPhpverDir, dedTestSlug), []byte("8.4"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := runCmd
	runCmd = func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		if len(args) > 0 && args[len(args)-1] == "jabali-fpm@"+dedTestSlug+".service" {
			return nil, nil, errors.New("exit status 3")
		}
		return nil, nil, nil
	}
	t.Cleanup(func() { runCmd = prev })
	out, err := phpPoolDedicatedListHandler(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(phpPoolDedicatedListResponse).Masters
	if len(got) != 1 || got[0].Slug != dedTestSlug || got[0].Active {
		t.Fatalf("list = %+v, want the one master reported inactive", got)
	}
}

// Finding C: a dedicated master that hit its start limit is cleared with
// reset-failed before it is reloaded or restarted. Since GH #2698 the account
// master is too: a deliberate restart must not count toward the start limit.
func TestRestartOrReloadClearsFailedDedicatedMaster(t *testing.T) {
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	calls := stubExec(t)
	if err := restartOrReloadUserFPM(context.Background(), dedTestSlug, false); err != nil {
		t.Fatal(err)
	}
	unit := "jabali-fpm@" + dedTestSlug + ".service"
	reset := indexOfCall(*calls, "systemctl", "reset-failed", unit)
	reload := indexOfCall(*calls, "systemctl", "reload", unit)
	if reset < 0 || reload < 0 || reset > reload {
		t.Fatalf("reset-failed must come before reload; calls=%v", *calls)
	}

	*calls = nil
	if err := restartOrReloadUserFPM(context.Background(), "bob", false); err != nil {
		t.Fatal(err)
	}
	bobUnit := "jabali-fpm@bob.service"
	reset = indexOfCall(*calls, "systemctl", "reset-failed", bobUnit)
	reload = indexOfCall(*calls, "systemctl", "reload", bobUnit)
	if reset < 0 || reload < 0 || reset > reload {
		t.Fatalf("account master: reset-failed must come before reload; calls=%v", *calls)
	}
}
