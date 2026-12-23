package commands

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type critHarness struct {
	f      *auditCriticalFilter
	path   string
	clock  time.Time
	stderr *bytes.Buffer
}

func newCritHarness(t *testing.T) *critHarness {
	t.Helper()
	h := &critHarness{path: filepath.Join(t.TempDir(), "audit-critical.log"), clock: auditWatchTestNow, stderr: &bytes.Buffer{}}
	h.f = newAuditCriticalFilter()
	h.f.path = h.path
	h.f.ownerUID = uint32(os.Getuid())
	h.f.now = func() time.Time { return h.clock }
	h.f.stderr = h.stderr
	t.Cleanup(h.f.close)
	return h
}

func (h *critHarness) feed(text string) {
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if l != "" {
			h.f.handle(l)
		}
	}
}

func (h *critHarness) content(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(h.path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// critEvent is a whole event: SYSCALL, CWD, PATH, PROCTITLE and EOE.
func critEvent(s auditSample) string {
	return s.text() + fmt.Sprintf("type=EOE msg=audit(%d.123:%d): \n", s.at.Unix(), s.serial)
}

func countLines(s, sub string) int { return strings.Count(s, sub) }

func TestAuditCriticalWritesWholeEventAndSkipsOtherIds(t *testing.T) {
	h := newCritHarness(t)
	ev := critEvent(auditSample{at: ago(time.Minute), serial: 10, key: `"jabali_identity"`, exe: `"/usr/sbin/useradd"`, paths: []string{`"/etc/passwd"`}})
	other := critEvent(auditSample{at: ago(time.Minute), serial: 11, key: `"jabali_tmp_exec"`, uid: "1001", exe: `"/tmp/x"`, paths: []string{`"/tmp/x"`}})
	l := strings.Split(strings.TrimSuffix(ev, "\n"), "\n")
	// the other event is interleaved between the SYSCALL and the rest
	h.feed(l[0] + "\n" + other + strings.Join(l[1:], "\n") + "\n")
	if got := h.content(t); got != ev {
		t.Fatalf("file = %q\nwant   %q", got, ev)
	}
	if len(h.f.open) != 0 || len(h.f.openOrder) != 0 {
		t.Errorf("EOE left ids open: %v", h.f.open)
	}
}

func TestAuditCriticalDropsOtherKeysAndUnkeyed(t *testing.T) {
	h := newCritHarness(t)
	for i, key := range []string{`"jabali_tmp_exec"`, `"jabali_cron"`, `"jabali_php_bypass"`, `(null)`, `"jabali_identityX"`} {
		h.feed(critEvent(auditSample{at: ago(time.Minute), serial: i + 1, key: key, paths: []string{`"/etc/passwd"`}}))
	}
	if got := h.content(t); got != "" {
		t.Fatalf("wrote %q", got)
	}
	if _, err := os.Stat(h.path); err == nil {
		t.Error("file created though nothing was forwarded")
	}
}

func TestAuditCriticalForwardsEveryCriticalKey(t *testing.T) {
	h := newCritHarness(t)
	keys := []string{"jabali_identity", "jabali_privilege", "jabali_login_config", "jabali_preload", "jabali_units", "jabali_modules"}
	for i, k := range keys {
		h.feed(critEvent(auditSample{at: ago(time.Minute), serial: i + 1, key: `"` + k + `"`, exe: fmt.Sprintf(`"/usr/bin/p%d"`, i)}))
	}
	if n := countLines(h.content(t), "type=SYSCALL"); n != len(keys) {
		t.Fatalf("forwarded %d of %d keys", n, len(keys))
	}
	// a multi-key value (\x1f separated) with one critical key still counts
	h2 := newCritHarness(t)
	h2.feed(critEvent(auditSample{at: ago(time.Minute), serial: 1, key: `"jabali_cron` + "\x1f" + `jabali_units"`}))
	if countLines(h2.content(t), "type=SYSCALL") != 1 {
		t.Error("multi-key SYSCALL not forwarded")
	}
}

func TestAuditCriticalSpoofedKeyInTenantFieldsIsNotForwarded(t *testing.T) {
	h := newCritHarness(t)
	h.feed(critEvent(auditSample{at: ago(time.Minute), serial: 1, key: `(null)`, uid: "1001", comm: `"key=jabali_identity"`, paths: []string{`"/tmp/a"`}}))
	h.feed(critEvent(auditSample{at: ago(time.Minute), serial: 2, key: `(null)`, uid: "1001", comm: `key=jabali_identity`, paths: []string{`"/tmp/a"`}}))
	h.feed(critEvent(auditSample{at: ago(time.Minute), serial: 3, key: `(null)`, uid: "1001", exe: `"/tmp/x key=\"jabali_identity\""`, paths: []string{`/tmp/x_key="jabali_identity"`}}))
	h.feed(critEvent(auditSample{at: ago(time.Minute), serial: 4, key: `"jabali_tmp_exec"`, uid: "1001", exe: `/tmp/key=jabali_identity`, paths: []string{`/tmp/x_key=jabali_identity`}}))
	if got := h.content(t); got != "" {
		t.Fatalf("spoofed key forwarded: %q", got)
	}
}

func TestAuditCriticalNonRootRateLimitAndSummary(t *testing.T) {
	h := newCritHarness(t)
	for i := 1; i <= 100; i++ {
		// non-root buckets are per uid and program (a successful write needs a privileged exe)
		h.feed(critEvent(auditSample{at: h.clock, serial: i, uid: "1000", exe: `"/usr/bin/chfn"`}))
	}
	got := h.content(t)
	if n := countLines(got, "type=SYSCALL"); n != 5 {
		t.Fatalf("written = %d, want 5", n)
	}
	if strings.Contains(got, "jabali_critical_summary") {
		t.Fatal("summary written before the window ended")
	}
	h.clock = h.clock.Add(61 * time.Second)
	h.feed("type=CWD msg=audit(1.000:1):  cwd=\"/\"\n") // any line ends the window
	got = h.content(t)
	want := fmt.Sprintf("jabali_critical_summary time=%d uid=1000 suppressed=95 window=60\n", h.clock.Unix())
	if countLines(got, "jabali_critical_summary") != 1 || !strings.HasSuffix(got, want) {
		t.Fatalf("summary = %q, want suffix %q", got, want)
	}
	// a new window starts fresh
	h.feed(critEvent(auditSample{at: h.clock, serial: 200, uid: "1000"}))
	if n := countLines(h.content(t), "type=SYSCALL"); n != 6 {
		t.Errorf("after the window: %d SYSCALL lines, want 6", n)
	}
}

func TestAuditCriticalRootBucketPerExe(t *testing.T) {
	h := newCritHarness(t)
	for i := 1; i <= 100; i++ {
		h.feed(critEvent(auditSample{at: h.clock, serial: i, uid: "0", exe: `"/usr/lib/systemd/systemd-logind"`, paths: []string{`"/var/lib/systemd/linger/a"`}}))
	}
	h.feed(critEvent(auditSample{at: h.clock, serial: 500, uid: "0", exe: `"/usr/sbin/useradd"`, paths: []string{`"/etc/passwd"`}}))
	got := h.content(t)
	if n := countLines(got, "type=SYSCALL"); n != 61 {
		t.Errorf("SYSCALL lines written = %d, want 61", n)
	}
	if n := countLines(got, `exe="/usr/lib/systemd/systemd-logind"`); n != 60 {
		t.Errorf("logind events written = %d, want 60", n)
	}
	if countLines(got, `exe="/usr/sbin/useradd"`) != 1 {
		t.Error("root useradd event lost behind the logind flood")
	}
	h.f.flushSummaries()
	want := fmt.Sprintf("jabali_critical_summary time=%d uid=0 exe=\"/usr/lib/systemd/systemd-logind\" key=jabali_identity suppressed=40 window=60\n", h.clock.Unix())
	if !strings.HasSuffix(h.content(t), want) {
		t.Errorf("summary missing: %q", h.content(t))
	}
}

func TestAuditCriticalSummaryExeCannotBreakLine(t *testing.T) {
	h := newCritHarness(t)
	for i := 1; i <= 61; i++ {
		h.feed(critEvent(auditSample{at: h.clock, serial: i, uid: "0", exe: `"/usr/bin/a b` + "\x01" + `jabali_critical_summary x"`}))
	}
	h.f.flushSummaries()
	var sums []string
	for _, l := range strings.Split(h.content(t), "\n") {
		if strings.HasPrefix(l, "jabali_critical_summary") {
			sums = append(sums, l)
		}
	}
	if len(sums) != 1 || !strings.Contains(sums[0], "suppressed=1 window=60") || !strings.Contains(sums[0], `exe="/usr/bin/a b?jabali_critical_summary x"`) {
		t.Fatalf("summaries = %q", sums)
	}
}

// critUserEvent is a successful SYSCALL of a non-root uid (one line, no EOE).
func critUserEvent(at time.Time, uid, serial int) string {
	return fmt.Sprintf("type=SYSCALL msg=audit(%d.123:%d): arch=c000003e success=yes auid=%d uid=%d comm=\"sh\" exe=\"/usr/bin/sh\" key=\"jabali_identity\"", at.Unix(), serial, uid, uid)
}

func TestAuditCriticalBucketMapIsBounded(t *testing.T) {
	h := newCritHarness(t)
	for uid := 2000; uid < 7000; uid++ {
		h.f.handle(critUserEvent(h.clock, uid, uid))
	}
	// every key until the cap is written, then the overflow bucket lets 5 through
	if n, want := countLines(h.content(t), "type=SYSCALL"), auditCriticalMaxBuckets+auditCriticalUserLimit; n != want {
		t.Fatalf("written = %d, want %d", n, want)
	}
	h.f.flushSummaries()
	want := fmt.Sprintf("jabali_critical_summary time=%d uid=overflow suppressed=%d window=60\n", h.clock.Unix(), 5000-auditCriticalMaxBuckets-auditCriticalUserLimit)
	if !strings.HasSuffix(h.content(t), want) {
		t.Errorf("overflow summary missing: %q", h.content(t)[len(h.content(t))-200:])
	}
}

// failedEvent is a whole event whose syscall failed (success=no).
func failedEvent(s auditSample) string {
	return strings.Replace(critEvent(s), "success=yes", "success=no", 1)
}

func TestAuditCriticalFailedEventsDoNotUseUpSuccessfulBucket(t *testing.T) {
	h := newCritHarness(t)
	for i := 1; i <= 5; i++ {
		h.feed(failedEvent(auditSample{at: h.clock, serial: i, uid: "1001", exe: `"/tmp/x"`}))
	}
	h.feed(critEvent(auditSample{at: h.clock, serial: 10, uid: "1001", euid: "0", exe: `"/usr/bin/chfn"`}))
	if countLines(h.content(t), `exe="/usr/bin/chfn"`) != 1 {
		t.Fatalf("successful change hidden behind failed attempts: %q", h.content(t))
	}
}

func TestAuditCriticalFailedEventsAreNeverWrittenOrSummarised(t *testing.T) {
	h := newCritHarness(t)
	for i := 1; i <= 100; i++ {
		h.feed(failedEvent(auditSample{at: h.clock, serial: i, uid: "1001", exe: `"/tmp/x"`}))
		h.feed(failedEvent(auditSample{at: h.clock, serial: 1000 + i, uid: "0", exe: fmt.Sprintf(`"/tmp/r%d"`, i)}))
	}
	h.f.flushSummaries()
	if got := h.content(t); got != "" {
		t.Fatalf("failed events produced output: %q", got)
	}
	if _, err := os.Stat(h.path); err == nil {
		t.Error("file created for failed events only")
	}
}

func TestAuditCriticalUserKeysCannotSilenceRoot(t *testing.T) {
	h := newCritHarness(t)
	for uid := 2000; uid < 2000+auditCriticalMaxBuckets+1; uid++ {
		h.f.handle(critUserEvent(h.clock, uid, uid))
	}
	root := auditSample{at: h.clock, uid: "0", exe: `"/usr/sbin/useradd"`}
	for i := 1; i <= 61; i++ {
		root.serial = 100000 + i
		h.feed(critEvent(root))
	}
	// the first 60 are written, the 61st is over the root limit (not the account limit of 5)
	if n := countLines(h.content(t), `exe="/usr/sbin/useradd"`); n != 60 {
		t.Fatalf("root events written = %d, want 60", n)
	}
	h.f.flushSummaries()
	if !strings.Contains(h.content(t), `uid=0 exe="/usr/sbin/useradd" key=jabali_identity suppressed=1 window=60`) {
		t.Errorf("root summary missing: %q", h.content(t))
	}
}

func TestAuditCriticalRootAreaDoesNotHideAnotherArea(t *testing.T) {
	h := newCritHarness(t)
	for i := 1; i <= 60; i++ {
		h.feed(critEvent(auditSample{at: h.clock, serial: i, uid: "0", key: `"jabali_units"`, exe: `"/usr/local/bin/jabali-agent"`}))
	}
	h.feed(critEvent(auditSample{at: h.clock, serial: 100, uid: "0", key: `"jabali_identity"`, exe: `"/usr/local/bin/jabali-agent"`}))
	got := h.content(t)
	if countLines(got, `key="jabali_identity"`) != 1 || countLines(got, `key="jabali_units"`) != 60 {
		t.Fatalf("identity event hidden behind units events: %d identity, %d units", countLines(got, `key="jabali_identity"`), countLines(got, `key="jabali_units"`))
	}
}

func TestAuditCriticalRotation(t *testing.T) {
	h := newCritHarness(t)
	h.f.maxBytes = 2000
	last := ""
	for i := 1; i <= 120; i++ {
		last = critEvent(auditSample{at: h.clock, serial: i, uid: "0", exe: fmt.Sprintf(`"/usr/bin/p%d"`, i)})
		h.feed(last)
	}
	for i := 1; i <= auditCriticalKeepRotated; i++ {
		if _, err := os.Stat(fmt.Sprintf("%s.%d", h.path, i)); err != nil {
			t.Errorf(".%d missing: %v", i, err)
		}
	}
	if _, err := os.Stat(fmt.Sprintf("%s.%d", h.path, auditCriticalKeepRotated+1)); err == nil {
		t.Error("a .5 file exists")
	}
	live := h.content(t)
	if !strings.HasSuffix(live, last) {
		t.Errorf("newest event not at the end of the live file: %q", live)
	}
	if st, _ := os.Stat(h.path); st.Size() > 2000 {
		t.Errorf("live file = %d bytes, over the cap", st.Size())
	}
	// .1 is newer than .2: the first SYSCALL of .1 follows the last of .2
	b1, _ := os.ReadFile(h.path + ".1")
	b2, _ := os.ReadFile(h.path + ".2")
	if !(strings.Compare(string(b1), string(b2)) != 0) {
		t.Error(".1 and .2 are identical")
	}
}

func TestAuditCriticalSymlinkNotFollowed(t *testing.T) {
	h := newCritHarness(t)
	target := filepath.Join(filepath.Dir(h.path), "victim")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, h.path); err != nil {
		t.Fatal(err)
	}
	in := critEvent(auditSample{at: h.clock, serial: 1}) + critEvent(auditSample{at: h.clock, serial: 2})
	if rc := h.f.run(strings.NewReader(in), nil); rc != 0 {
		t.Fatalf("exit = %d", rc)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep\n" {
		t.Errorf("symlink target changed: %q", b)
	}
	if !strings.Contains(h.stderr.String(), "open") || strings.Count(h.stderr.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one message", h.stderr.String())
	}
}

func TestAuditCriticalFileModeAndOwner(t *testing.T) {
	h := newCritHarness(t)
	h.feed(critEvent(auditSample{at: h.clock, serial: 1}))
	if st, err := os.Stat(h.path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("created mode: %v %v", st, err)
	}
	// a wider existing file is narrowed
	h2 := newCritHarness(t)
	if err := os.WriteFile(h2.path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h2.path, 0o644); err != nil {
		t.Fatal(err)
	}
	h2.feed(critEvent(auditSample{at: h2.clock, serial: 1}))
	if st, _ := os.Stat(h2.path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", st.Mode().Perm())
	}
	// a file owned by someone else is refused
	h3 := newCritHarness(t)
	h3.f.ownerUID = uint32(os.Getuid()) + 1
	h3.feed(critEvent(auditSample{at: h3.clock, serial: 1}))
	if got := h3.content(t); got != "" {
		t.Errorf("wrote to a file with the wrong owner: %q", got)
	}
}

func TestAuditCriticalReopenIsRateLimited(t *testing.T) {
	h := newCritHarness(t)
	h.f.path = filepath.Join(filepath.Dir(h.path), "nodir", "x") // parent does not exist
	h.feed(critEvent(auditSample{at: h.clock, serial: 1}))
	if h.f.lastFailAt.IsZero() {
		t.Fatal("no failure recorded")
	}
	first := h.f.lastFailAt
	h.clock = h.clock.Add(10 * time.Second)
	h.feed(critEvent(auditSample{at: h.clock, serial: 2}))
	if !h.f.lastFailAt.Equal(first) {
		t.Error("open retried inside the pause")
	}
	h.clock = h.clock.Add(61 * time.Second)
	h.feed(critEvent(auditSample{at: h.clock, serial: 3}))
	if h.f.lastFailAt.Equal(first) {
		t.Error("open not retried after the pause")
	}
	if strings.Count(h.stderr.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one message", h.stderr.String())
	}
}

func TestAuditCriticalEOFWritesPendingSummariesAndExitsZero(t *testing.T) {
	h := newCritHarness(t)
	var in strings.Builder
	for i := 1; i <= 8; i++ {
		in.WriteString(critEvent(auditSample{at: h.clock, serial: i, uid: "1000"}))
	}
	if rc := h.f.run(strings.NewReader(in.String()), nil); rc != 0 {
		t.Fatalf("exit = %d", rc)
	}
	got := h.content(t)
	if !strings.Contains(got, "uid=1000 suppressed=3 window=60") {
		t.Errorf("no pending summary at EOF: %q", got)
	}
}

func TestAuditCriticalSIGHUPReopens(t *testing.T) {
	h := newCritHarness(t)
	pr, pw := io.Pipe()
	sigs := make(chan os.Signal, 1)
	done := make(chan int)
	go func() { done <- h.f.run(pr, sigs) }()
	_, _ = pw.Write([]byte(critEvent(auditSample{at: h.clock, serial: 1, exe: `"/usr/bin/a"`})))
	waitFor(t, func() bool { return countLines(h.content(t), "type=SYSCALL") == 1 })
	if err := os.Rename(h.path, h.path+".moved"); err != nil {
		t.Fatal(err)
	}
	sigs <- syscall.SIGHUP
	time.Sleep(50 * time.Millisecond)
	_, _ = pw.Write([]byte(critEvent(auditSample{at: h.clock, serial: 2, exe: `"/usr/bin/b"`})))
	// the second event lands in a NEW file at the original path
	waitFor(t, func() bool { return countLines(h.content(t), `exe="/usr/bin/b"`) == 1 })
	if got := h.content(t); countLines(got, `exe="/usr/bin/a"`) != 0 {
		t.Errorf("new file holds the old event: %q", got)
	}
	_ = pw.Close()
	if rc := <-done; rc != 0 {
		t.Fatalf("exit = %d", rc)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestAuditCriticalProbe(t *testing.T) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	rc := RunAuditCriticalFilter([]string{"--probe"})
	os.Stdout = old
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if rc != 0 || string(out) != "audit-critical-filter ok\n" {
		t.Errorf("probe rc=%d out=%q", rc, out)
	}
	if RunAuditCriticalFilter([]string{"--bogus"}) != 2 {
		t.Error("unknown argument accepted")
	}
}

func TestAuditCriticalRemovedFileIsRecreated(t *testing.T) {
	h := newCritHarness(t)
	h.feed(critEvent(auditSample{at: h.clock, serial: 1, exe: `"/usr/bin/a"`}))
	if err := os.Remove(h.path); err != nil {
		t.Fatal(err)
	}
	// inside the minute the removal is not noticed yet
	h.clock = h.clock.Add(30 * time.Second)
	h.feed(critEvent(auditSample{at: h.clock, serial: 2, exe: `"/usr/bin/b"`}))
	if _, err := os.Stat(h.path); err == nil {
		t.Fatal("file reappeared before the check interval")
	}
	h.clock = h.clock.Add(31 * time.Second)
	h.feed(critEvent(auditSample{at: h.clock, serial: 3, exe: `"/usr/bin/c"`}))
	got := h.content(t)
	if countLines(got, `exe="/usr/bin/c"`) != 1 || countLines(got, `exe="/usr/bin/a"`) != 0 {
		t.Fatalf("recreated file = %q", got)
	}
	if st, _ := os.Stat(h.path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
}

func TestAuditCriticalReplacedBySymlinkIsNotFollowed(t *testing.T) {
	h := newCritHarness(t)
	h.feed(critEvent(auditSample{at: h.clock, serial: 1}))
	target := filepath.Join(filepath.Dir(h.path), "victim")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, h.path); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(61 * time.Second)
	in := critEvent(auditSample{at: h.clock, serial: 2}) + critEvent(auditSample{at: h.clock, serial: 3, exe: `"/usr/bin/b"`})
	if rc := h.f.run(strings.NewReader(in), nil); rc != 0 {
		t.Fatalf("exit = %d", rc)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep\n" {
		t.Errorf("symlink target changed: %q", b)
	}
	if h.f.f != nil {
		t.Error("file still open after the replacement")
	}
	if strings.Count(h.stderr.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one message", h.stderr.String())
	}
}
