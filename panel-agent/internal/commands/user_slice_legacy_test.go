package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// legacyHarness points the handlers at a temp systemd root and records every
// command. show maps a unit name to the (TasksCurrent output, error) it gets.
type legacyHarness struct {
	root  string
	calls []string
	tasks string
	showE error
	// cg is the ControlGroup path shown for a slice; cgE fails that query.
	cg  string
	cgE error
}

func newLegacyHarness(t *testing.T, users ...string) *legacyHarness {
	t.Helper()
	setupUserSliceEnsureLifecycle(t, users...)
	h := &legacyHarness{root: t.TempDir(), tasks: "0"}
	oldRun, oldRoot := runCmd, systemdRoot
	t.Cleanup(func() {
		testMutex.Lock()
		runCmd, systemdRoot = oldRun, oldRoot
		testMutex.Unlock()
	})
	testMutex.Lock()
	runCmd = func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		h.calls = append(h.calls, name+" "+strings.Join(args, " "))
		switch {
		case name == "id" && len(args) > 0 && args[0] == "-u":
			return []byte("1500\n"), nil, nil
		case name == "id":
			return []byte("x jabali-redis-clients\n"), nil, nil
		case name == "systemctl" && len(args) > 2 && args[0] == "show" && args[2] == "ControlGroup":
			if h.cgE != nil {
				return nil, nil, h.cgE
			}
			return []byte(h.cg + "\n"), nil, nil
		case name == "systemctl" && len(args) > 0 && args[0] == "show":
			if h.showE != nil {
				return nil, nil, h.showE
			}
			return []byte(h.tasks + "\n"), nil, nil
		}
		return nil, nil, nil
	}
	systemdRoot = func() string { return h.root }
	testMutex.Unlock()
	return h
}

func (h *legacyHarness) has(call string) bool {
	for _, c := range h.calls {
		if c == call {
			return true
		}
	}
	return false
}

func (h *legacyHarness) index(call string) int {
	for i, c := range h.calls {
		if c == call {
			return i
		}
	}
	return -1
}

func (h *legacyHarness) write(t *testing.T, rel, content string) string {
	t.Helper()
	p := filepath.Join(h.root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0644))
	return p
}

func ensureJSON(t *testing.T, user string) map[string]any {
	t.Helper()
	params, _ := json.Marshal(userSliceEnsureParams{Username: user})
	res, err := userSliceEnsureHandler(context.Background(), params)
	require.NoError(t, err)
	b, _ := json.Marshal(res)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

const legacyLimits = "[Slice]\nCPUQuota=150%\nMemoryMax=512M\nTasksMax=300\n"

func TestLegacyEnsure_CopiesLimitsByteForByte(t *testing.T) {
	h := newLegacyHarness(t, "a-b")
	h.tasks = "3" // keep the legacy slice; only the copy is under test
	h.write(t, "jabali-user-a-b.slice", "[Slice]\n")
	h.write(t, "jabali-user-a-b.slice.d/limits.conf", legacyLimits)
	ensureJSON(t, "a-b")
	got, err := os.ReadFile(filepath.Join(h.root, agentwire.UserSliceName("a-b")+".d", "limits.conf"))
	require.NoError(t, err)
	assert.Equal(t, legacyLimits, string(got))
	// The copy exists before the daemon-reload that precedes any restart.
	assert.True(t, h.has("systemctl daemon-reload"))
}

func TestLegacyEnsure_ExistingNewLimitsNotOverwritten(t *testing.T) {
	h := newLegacyHarness(t, "a-b")
	h.tasks = "3"
	h.write(t, "jabali-user-a-b.slice.d/limits.conf", legacyLimits)
	np := h.write(t, agentwire.UserSliceName("a-b")+".d/limits.conf", "[Slice]\nTasksMax=7\n")
	ensureJSON(t, "a-b")
	got, _ := os.ReadFile(np)
	assert.Equal(t, "[Slice]\nTasksMax=7\n", string(got))
}

func TestLegacyEnsure_DashlessUserNoLegacyLookups(t *testing.T) {
	h := newLegacyHarness(t, "ab")
	h.write(t, "jabali-user-ab.slice", "[Slice]\n")
	ensureJSON(t, "ab")
	for _, c := range h.calls {
		assert.False(t, strings.HasPrefix(c, "systemctl show"), "unexpected lookup: %s", c)
	}
	_, err := os.Stat(filepath.Join(h.root, "jabali-user-ab.slice"))
	assert.NoError(t, err, "a dashless account's own slice file stays")
}

func TestLegacyEnsure_FPMRestartOnlyWhenDropinChanged(t *testing.T) {
	h := newLegacyHarness(t, "a-b")
	h.tasks = "3"
	ensureJSON(t, "a-b")
	restart := "systemctl try-restart jabali-fpm@a-b.service"
	require.True(t, h.has(restart), "calls=%v", h.calls)
	assert.Greater(t, h.index(restart), h.index("systemctl daemon-reload"))
	h.calls = nil
	ensureJSON(t, "a-b")
	assert.False(t, h.has(restart), "unchanged drop-in must not restart; calls=%v", h.calls)
}

func TestLegacyEnsure_VersionedDropinTryRestart(t *testing.T) {
	root := t.TempDir()
	t.Setenv("JABALI_SYSTEMD_ROOT", root)
	var calls []string
	prev := execCommandContext
	execCommandContext = fakeExec(&calls)
	t.Cleanup(func() { execCommandContext = prev })
	require.NoError(t, ensureVersionedFPMDropin(context.Background(), "a-b-php8.2", "a-b"))
	assert.Contains(t, calls, "systemctl try-restart jabali-fpm@a-b-php8.2.service")
	calls = nil
	require.NoError(t, ensureVersionedFPMDropin(context.Background(), "a-b-php8.2", "a-b"))
	assert.Empty(t, calls, "unchanged drop-in runs nothing")
	// The skip switch covers both commands.
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "1")
	require.NoError(t, ensureVersionedFPMDropin(context.Background(), "x-php8.3", "x"))
	assert.Empty(t, calls)
}

func TestLegacyEnsure_Cleanup(t *testing.T) {
	legacy := "jabali-user-a-b.slice"
	setup := func(t *testing.T, extra bool) *legacyHarness {
		h := newLegacyHarness(t, "a-b")
		h.write(t, legacy, "[Slice]\n")
		h.write(t, legacy+".d/limits.conf", legacyLimits)
		if extra {
			h.write(t, legacy+".d/other.conf", "keep\n")
		}
		return h
	}
	exists := func(h *legacyHarness, rel string) bool {
		_, err := os.Stat(filepath.Join(h.root, rel))
		return err == nil
	}

	t.Run("zero tasks removes files and empty dir", func(t *testing.T) {
		h := setup(t, false)
		m := ensureJSON(t, "a-b")
		assert.True(t, h.has("systemctl stop "+legacy))
		assert.False(t, exists(h, legacy))
		assert.False(t, exists(h, legacy+".d"))
		assert.Nil(t, m["legacy_slice_pending"])
	})
	t.Run("zero tasks keeps a dir with another file", func(t *testing.T) {
		h := setup(t, true)
		ensureJSON(t, "a-b")
		assert.False(t, exists(h, legacy))
		assert.False(t, exists(h, legacy+".d/limits.conf"))
		assert.True(t, exists(h, legacy+".d/other.conf"))
	})
	t.Run("tasks left means nothing removed and pending", func(t *testing.T) {
		h := setup(t, false)
		h.tasks = "3"
		m := ensureJSON(t, "a-b")
		assert.False(t, h.has("systemctl stop "+legacy))
		assert.True(t, exists(h, legacy))
		assert.True(t, exists(h, legacy+".d/limits.conf"))
		assert.Equal(t, true, m["legacy_slice_pending"])
	})
	t.Run("show error means nothing removed", func(t *testing.T) {
		h := setup(t, false)
		h.showE = os.ErrPermission
		ensureJSON(t, "a-b")
		assert.True(t, exists(h, legacy))
		assert.True(t, exists(h, legacy+".d/limits.conf"))
		assert.False(t, h.has("systemctl stop "+legacy))
	})
}

func TestLegacyUserSliceName_NeverEqualsUserSliceName(t *testing.T) {
	names := []string{"a-b", "a--b", "a-", "ab-", "a-b-c", "a_b-c", "x-1"}
	for _, n := range names {
		l, ok := legacyUserSliceName(n)
		require.True(t, ok, n)
		assert.NotEqual(t, agentwire.UserSliceName(n), l, n)
		_, parsed := agentwire.ParseUserSliceName(l)
		assert.False(t, parsed, "a legacy name is not an escaped one: %s", l)
		// And no other account's escaped slice equals it.
		for _, o := range names {
			assert.NotEqual(t, agentwire.UserSliceName(o), l)
		}
	}
	for _, n := range []string{"ab", "a_b", "a1"} {
		l, ok := legacyUserSliceName(n)
		assert.False(t, ok)
		assert.Equal(t, "", l)
	}
}

func TestLegacyRemove_ExactNamesOnly(t *testing.T) {
	h := newLegacyHarness(t)
	h.write(t, "jabali-user-a-b.slice", "[Slice]\n")
	h.write(t, "jabali-user-a-b.slice.d/limits.conf", legacyLimits)
	h.write(t, agentwire.UserSliceName("a-b"), "[Slice]\n")
	sib := h.write(t, "jabali-user-a.slice", "[Slice]\n")
	sibLimits := h.write(t, "jabali-user-a.slice.d/limits.conf", legacyLimits)
	params, _ := json.Marshal(userSliceRemoveParams{Username: "a-b"})
	_, err := userSliceRemoveHandler(context.Background(), params)
	require.NoError(t, err)
	for _, rel := range []string{"jabali-user-a-b.slice", "jabali-user-a-b.slice.d/limits.conf", "jabali-user-a-b.slice.d", agentwire.UserSliceName("a-b")} {
		_, serr := os.Stat(filepath.Join(h.root, rel))
		assert.True(t, os.IsNotExist(serr), rel)
	}
	for _, p := range []string{sib, sibLimits} {
		_, serr := os.Stat(p)
		assert.NoError(t, serr, "another account's file must stay: %s", p)
	}
	assert.True(t, h.has("systemctl stop jabali-user-a-b.slice"))
}

// fakeExec records each command and runs `true` in its place.
func fakeExec(calls *[]string) func(context.Context, string, ...string) *exec.Cmd {
	return func(ctx context.Context, name string, args ...string) *exec.Cmd {
		*calls = append(*calls, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "true")
	}
}

func TestLegacyRemove_BusyLegacySliceNotStopped(t *testing.T) {
	h := newLegacyHarness(t)
	h.tasks = "3" // e.g. another account's slice nested under this one
	h.write(t, "jabali-user-a-b.slice", "[Slice]\n")
	params, _ := json.Marshal(userSliceRemoveParams{Username: "a-b"})
	_, err := userSliceRemoveHandler(context.Background(), params)
	require.NoError(t, err)
	assert.False(t, h.has("systemctl stop jabali-user-a-b.slice"), "calls=%v", h.calls)
	_, serr := os.Stat(filepath.Join(h.root, "jabali-user-a-b.slice"))
	assert.True(t, os.IsNotExist(serr), "the account's own legacy file still goes")
}

// legacyCgroup builds a fake cgroup tree: the legacy slice dir holds the given
// children (dirs) and points the harness and legacyCgroupRoot at it.
func legacyCgroup(t *testing.T, h *legacyHarness, children ...string) {
	t.Helper()
	croot := t.TempDir()
	h.cg = "/jabali.slice/jabali-user.slice/jabali-user-a-b.slice"
	for _, c := range children {
		require.NoError(t, os.MkdirAll(filepath.Join(croot, h.cg, c), 0755))
	}
	old := legacyCgroupRoot
	legacyCgroupRoot = croot
	t.Cleanup(func() { legacyCgroupRoot = old })
}

func (h *legacyHarness) restarts() []string {
	var out []string
	for _, c := range h.calls {
		if strings.HasPrefix(c, "systemctl try-restart ") {
			out = append(out, c)
		}
	}
	return out
}

func TestLegacyEnsure_BusySliceRestartsOnlyFPMMasters(t *testing.T) {
	h := newLegacyHarness(t, "a-b")
	h.tasks = "3"
	h.write(t, "jabali-user-a-b.slice", "[Slice]\n")
	legacyCgroup(t, h, "jabali-fpm@a-b.service", "jabali-fpm@a-b-php83.service",
		"jabali-user-a-b-c.slice", "docker-x.scope", "jabali-cron-01ABC.service")
	// The drop-in is already current, so no restart comes from the write path.
	h.write(t, "jabali-fpm@a-b.service.d/slice.conf", buildFPMDropinContent("a-b"))
	res := ensureJSON(t, "a-b")
	assert.Equal(t, true, res["legacy_slice_pending"])
	assert.ElementsMatch(t, []string{
		"systemctl try-restart jabali-fpm@a-b.service",
		"systemctl try-restart jabali-fpm@a-b-php83.service",
	}, h.restarts())
}

func TestLegacyEnsure_ControlGroupQueryFails(t *testing.T) {
	h := newLegacyHarness(t, "a-b")
	h.tasks = "3"
	h.write(t, "jabali-user-a-b.slice", "[Slice]\n")
	legacyCgroup(t, h, "jabali-fpm@a-b.service")
	h.cgE = assert.AnError
	h.write(t, "jabali-fpm@a-b.service.d/slice.conf", buildFPMDropinContent("a-b"))
	res := ensureJSON(t, "a-b")
	assert.Equal(t, true, res["legacy_slice_pending"])
	assert.Empty(t, h.restarts())
}

func TestLegacyEnsure_IdleSliceSkipsFPMRestart(t *testing.T) {
	h := newLegacyHarness(t, "a-b") // tasks "0": idle
	h.write(t, "jabali-user-a-b.slice", "[Slice]\n")
	legacyCgroup(t, h, "jabali-fpm@a-b.service")
	h.write(t, "jabali-fpm@a-b.service.d/slice.conf", buildFPMDropinContent("a-b"))
	res := ensureJSON(t, "a-b")
	assert.Nil(t, res["legacy_slice_pending"])
	assert.Empty(t, h.restarts())
	assert.False(t, h.has("systemctl show -p ControlGroup --value jabali-user-a-b.slice"))
}

func TestLegacyEnsure_DashlessUserNoControlGroupLookup(t *testing.T) {
	h := newLegacyHarness(t, "ab")
	h.tasks = "3"
	legacyCgroup(t, h, "jabali-fpm@ab.service")
	h.write(t, "jabali-fpm@ab.service.d/slice.conf", buildFPMDropinContent("ab"))
	ensureJSON(t, "ab")
	for _, c := range h.calls {
		assert.False(t, strings.HasPrefix(c, "systemctl show"), "unexpected lookup: %s", c)
	}
	assert.Empty(t, h.restarts())
}
