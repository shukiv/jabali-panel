package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const dedTestSlug = "alice-s01m8vp1fn0hdymv0hq2j5p7bq0"

// dedHarness points systemdRoot, the cgroup parent and the pin dir at temp
// dirs and records every systemctl call.
type dedHarness struct {
	sysDir, cgroupDir string
	calls             *[][]string
}

func newDedHarness(t *testing.T) dedHarness {
	t.Helper()
	h := dedHarness{sysDir: t.TempDir(), cgroupDir: t.TempDir()}
	oldRoot, oldCG, oldPins := systemdRoot, limitsCgroupParent, userPhpverDir
	systemdRoot = func() string { return h.sysDir }
	limitsCgroupParent = h.cgroupDir
	userPhpverDir = t.TempDir()
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	h.calls = stubRunCmd(t)
	t.Cleanup(func() { systemdRoot, limitsCgroupParent, userPhpverDir = oldRoot, oldCG, oldPins })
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
		{Slug: "alice-php8.4-s01m8vp1fn0hdymv0hq2j5p7bq0", Username: "alice"},
		{Slug: dedTestSlug, Username: "alice"},
		{Slug: "bob-s01m8vp1fn0hdymv0hq2j5p7bq0", Username: "bob"},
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
