package commands

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

var auditWatchTestNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// setupAuditWatch points the verb at a temp audit dir and a fixed clock.
func setupAuditWatch(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	oldPath, oldCap, oldNow, oldLookup := auditWatchLogPath, auditWatchScanCap, auditWatchNow, auditWatchLookupUserID
	auditWatchLogPath = filepath.Join(dir, "audit.log")
	auditWatchNow = func() time.Time { return auditWatchTestNow }
	auditWatchLookupUserID = func(uid string) (string, bool) {
		switch uid {
		case "0":
			return "root", true
		case "33":
			return "www-data", true
		case "1001":
			return "alice", true
		}
		return "", false
	}
	t.Cleanup(func() {
		auditWatchLogPath, auditWatchScanCap, auditWatchNow, auditWatchLookupUserID = oldPath, oldCap, oldNow, oldLookup
	})
}

type auditSample struct {
	at       time.Time
	serial   int
	key      string // already quoted as logged, e.g. `"jabali_identity"`
	auid     string
	uid      string
	euid     string // "" omits the token
	comm     string // as logged: quoted, hex or bare
	exe      string
	cwd      string
	paths    []string // PATH name values as logged (quoted, hex or bare)
	enriched bool
}

func (s auditSample) text() string {
	if s.auid == "" {
		s.auid = "4294967295"
	}
	if s.uid == "" {
		s.uid = "0"
	}
	if s.comm == "" {
		s.comm = `"sh"`
	}
	if s.exe == "" {
		s.exe = `"/usr/bin/sh"`
	}
	if s.key == "" {
		s.key = `"jabali_identity"`
	}
	if s.cwd == "" {
		s.cwd = `"/root"`
	}
	id := fmt.Sprintf("audit(%d.%03d:%d):", s.at.Unix(), 123, s.serial)
	var b strings.Builder
	euid := ""
	if s.euid != "" {
		euid = " euid=" + s.euid
	}
	fmt.Fprintf(&b, "type=SYSCALL msg=%s arch=c000003e syscall=257 success=yes exit=3 a0=ffffff9c a1=55d0c8 a2=241 a3=1b6 items=2 ppid=1 pid=%d auid=%s uid=%s gid=0%s suid=0 fsuid=0 egid=0 sgid=0 fsgid=0 tty=(none) ses=4294967295 comm=%s exe=%s subj=unconfined key=%s",
		id, 4000+s.serial, s.auid, s.uid, euid, s.comm, s.exe, s.key)
	if s.enriched {
		fmt.Fprintf(&b, "\x1dARCH=x86_64 SYSCALL=openat AUID=\"unset\" UID=\"%s\" GID=\"root\"", map[string]string{"0": "root", "33": "www-data", "1001": "alice"}[s.uid])
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "type=CWD msg=%s  cwd=%s\n", id, s.cwd)
	for i, p := range s.paths {
		nt := "NORMAL"
		if i == 0 && len(s.paths) > 1 {
			nt = "PARENT"
		}
		fmt.Fprintf(&b, "type=PATH msg=%s  item=%d name=%s inode=1 dev=fd:01 mode=0100644 ouid=0 ogid=0 rdev=00:00 nametype=%s cap_fp=0 cap_fi=0 cap_fe=0 cap_fver=0 cap_frootid=0\n", id, i, p, nt)
	}
	fmt.Fprintf(&b, "type=PROCTITLE msg=%s  proctitle=%s\n", id, hex.EncodeToString([]byte("sh -c id")))
	return b.String()
}

func writeAuditLog(t *testing.T, name string, samples ...auditSample) {
	t.Helper()
	var b strings.Builder
	for _, s := range samples {
		b.WriteString(s.text())
	}
	if err := os.WriteFile(name, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func callAuditWatch(t *testing.T, params string) (auditWatchResponse, error) {
	t.Helper()
	out, err := mwAuditWatchHandler(context.Background(), json.RawMessage(params))
	if err != nil {
		return auditWatchResponse{}, err
	}
	resp, ok := out.(auditWatchResponse)
	if !ok {
		t.Fatalf("unexpected response type %T", out)
	}
	return resp, nil
}

func isAuditWatchInvalid(err error) bool {
	var ae *agentwire.AgentError
	return errors.As(err, &ae) && ae.Code == agentwire.CodeInvalidArgument
}

func ago(d time.Duration) time.Time { return auditWatchTestNow.Add(-d) }

func TestAuditWatchKeyFilter(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(3 * time.Hour), serial: 1, key: `"jabali_identity"`, paths: []string{`"/etc/passwd"`}},
		auditSample{at: ago(2 * time.Hour), serial: 2, key: `"jabali_cron"`, paths: []string{`"/etc/cron.d/x"`}},
		auditSample{at: ago(1 * time.Hour), serial: 3, key: `"jabali_susp_exec"`, paths: []string{`"/usr/bin/sh"`}},
	)
	all, err := callAuditWatch(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Events) != 2 {
		t.Fatalf("empty keys = all watch keys: got %d events, want 2 (jabali_susp_exec is not a watch key)", len(all.Events))
	}
	one, err := callAuditWatch(t, `{"keys":["jabali_cron"]}`)
	if err != nil || len(one.Events) != 1 || one.Events[0].Key != "jabali_cron" {
		t.Fatalf("key filter: %+v err=%v", one, err)
	}
	if got := one.Events[0].Paths; len(got) != 1 || got[0] != "/etc/cron.d/x" {
		t.Fatalf("paths: %v", got)
	}
}

func TestAuditWatchUnknownKeyRefused(t *testing.T) {
	setupAuditWatch(t)
	for _, p := range []string{
		`{"keys":["jabali_susp_exec"]}`,
		`{"keys":["jabali_cron","nope"]}`,
		`{"keys":[""]}`,
	} {
		if _, err := callAuditWatch(t, p); !isAuditWatchInvalid(err) {
			t.Errorf("%s: want CodeInvalidArgument, got %v", p, err)
		}
	}
}

func TestAuditWatchSinceWindow(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(30 * time.Hour), serial: 1, paths: []string{`"/etc/passwd"`}},
		auditSample{at: ago(2 * time.Hour), serial: 2, paths: []string{`"/etc/shadow"`}},
	)
	r, err := callAuditWatch(t, `{}`) // default: last 24 h
	if err != nil || len(r.Events) != 1 || r.Events[0].Paths[0] != "/etc/shadow" {
		t.Fatalf("default window: %+v err=%v", r, err)
	}
	since := ago(48 * time.Hour).Format(time.RFC3339)
	r, err = callAuditWatch(t, fmt.Sprintf(`{"since":%q}`, since))
	if err != nil || len(r.Events) != 2 {
		t.Fatalf("48h window: %+v err=%v", r, err)
	}
}

func TestAuditWatchSinceTooOldRefused(t *testing.T) {
	setupAuditWatch(t)
	for _, p := range []string{
		fmt.Sprintf(`{"since":%q}`, ago(7*24*time.Hour+time.Minute).Format(time.RFC3339)),
		`{"since":"yesterday"}`,
		`{"limit":0}`,
		`{"limit":501}`,
		`{"limit":-1}`,
		`not json`,
	} {
		if _, err := callAuditWatch(t, p); !isAuditWatchInvalid(err) {
			t.Errorf("%s: want CodeInvalidArgument, got %v", p, err)
		}
	}
	if _, err := callAuditWatch(t, fmt.Sprintf(`{"since":%q}`, ago(6*24*time.Hour).Format(time.RFC3339))); err != nil {
		t.Errorf("6 days must be accepted: %v", err)
	}
}

func TestAuditWatchLimitNewestFirst(t *testing.T) {
	setupAuditWatch(t)
	var s []auditSample
	for i := 1; i <= 10; i++ {
		s = append(s, auditSample{at: ago(time.Duration(11-i) * time.Minute), serial: i, paths: []string{fmt.Sprintf(`"/etc/f%d"`, i)}})
	}
	writeAuditLog(t, auditWatchLogPath, s...)
	r, err := callAuditWatch(t, `{"limit":3}`)
	if err != nil || len(r.Events) != 3 {
		t.Fatalf("limit: %+v err=%v", r, err)
	}
	for i, want := range []string{"/etc/f10", "/etc/f9", "/etc/f8"} {
		if r.Events[i].Paths[0] != want {
			t.Errorf("event %d = %v, want %s (newest first)", i, r.Events[i].Paths, want)
		}
	}
	if r.Truncated {
		t.Error("limit alone must not set truncated")
	}
	if !r.Limited {
		t.Error("10 matches with limit 3: limited must be true")
	}
	if all, _ := callAuditWatch(t, `{"limit":10}`); all.Limited {
		t.Error("limit equal to the match count must not set limited")
	}
}

func TestAuditWatchRotatedFileRead(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath, auditSample{at: ago(1 * time.Hour), serial: 3, paths: []string{`"/etc/new"`}})
	rot1 := auditWatchLogPath + ".1"
	rot2 := auditWatchLogPath + ".2"
	rot3 := auditWatchLogPath + ".3"
	writeAuditLog(t, rot1, auditSample{at: ago(5 * time.Hour), serial: 2, paths: []string{`"/etc/mid"`}})
	// In-window records, but the files are older than the window: not read.
	writeAuditLog(t, rot2, auditSample{at: ago(6 * time.Hour), serial: 1, paths: []string{`"/etc/skipped"`}})
	writeAuditLog(t, rot3, auditSample{at: ago(7 * time.Hour), serial: 0, paths: []string{`"/etc/skipped3"`}})
	if err := os.Chtimes(rot1, ago(4*time.Hour), ago(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{rot2, rot3} {
		if err := os.Chtimes(p, ago(40*time.Hour), ago(40*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := callAuditWatch(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range r.Events {
		got = append(got, e.Paths[0])
	}
	if strings.Join(got, ",") != "/etc/new,/etc/mid" {
		t.Fatalf("rotated read order = %v, want [/etc/new /etc/mid]", got)
	}
}

func TestAuditWatchScanCapTruncated(t *testing.T) {
	setupAuditWatch(t)
	if auditWatchScanCapBytes != 64<<20 {
		t.Fatalf("scan cap is %d, want 64 MiB", auditWatchScanCapBytes)
	}
	var s []auditSample
	for i := 1; i <= 60; i++ {
		s = append(s, auditSample{at: ago(time.Duration(61-i) * time.Minute), serial: i, paths: []string{fmt.Sprintf(`"/etc/f%d"`, i)}})
	}
	writeAuditLog(t, auditWatchLogPath, s...)
	st, _ := os.Stat(auditWatchLogPath)

	auditWatchScanCap = st.Size() * 2
	r, err := callAuditWatch(t, `{"limit":500}`)
	if err != nil || r.Truncated || len(r.Events) != 60 {
		t.Fatalf("under cap: truncated=%v events=%d err=%v", r.Truncated, len(r.Events), err)
	}

	auditWatchScanCap = st.Size() / 3
	r, err = callAuditWatch(t, `{"limit":500}`)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Truncated {
		t.Fatal("cap hit: truncated must be true")
	}
	if len(r.Events) == 0 || len(r.Events) >= 60 {
		t.Fatalf("cap hit: got %d events, want some but not all", len(r.Events))
	}
	if r.Events[0].Paths[0] != "/etc/f60" {
		t.Errorf("cap must keep the newest part of the log, first = %v", r.Events[0].Paths)
	}
}

func TestAuditWatchExpectedLabelling(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		// panel agent: auid unset, uid=0, euid=0
		auditSample{at: ago(6 * time.Minute), serial: 1, exe: `"/usr/local/bin/jabali-agent"`, euid: "0", paths: []string{`"/etc/passwd"`}},
		// root login session (auid set) running useradd: never expected
		auditSample{at: ago(5 * time.Minute), serial: 2, auid: "1000", exe: `"/usr/sbin/useradd"`, euid: "0", paths: []string{`"/etc/passwd"`}},
		// uid=1001, auid unset, exe=systemctl: an FPM-style worker, not expected
		auditSample{at: ago(4 * time.Minute), serial: 3, uid: "1001", euid: "1001", exe: `"/usr/bin/systemctl"`, paths: []string{`"/etc/passwd"`}},
		// uid=0 but euid!=0
		auditSample{at: ago(3 * time.Minute), serial: 4, uid: "0", euid: "1001", exe: `"/usr/sbin/groupadd"`, paths: []string{`"/etc/passwd"`}},
		// unknown exe
		auditSample{at: ago(2 * time.Minute), serial: 5, euid: "0", exe: `"/tmp/evil"`, paths: []string{`"/etc/passwd"`}},
		// account tool, ENRICHED, no euid token
		auditSample{at: ago(1 * time.Minute), serial: 6, exe: `"/usr/sbin/usermod"`, enriched: true, paths: []string{`"/etc/passwd"`}},
	)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 6 {
		t.Fatalf("events=%d err=%v", len(r.Events), err)
	}
	type want struct {
		expected bool
		reason   string
	}
	byExe := map[string]want{
		"/usr/local/bin/jabali-agent": {true, "panel agent"},
		"/usr/sbin/useradd":           {false, ""}, // root login session
		"/usr/bin/systemctl":          {false, ""}, // uid 1001
		"/usr/sbin/groupadd":          {false, ""}, // euid 1001
		"/tmp/evil":                   {false, ""},
		"/usr/sbin/usermod":           {true, "account tool"},
	}
	for _, e := range r.Events {
		w, ok := byExe[e.Exe]
		if !ok {
			t.Fatalf("unexpected event %+v", e)
		}
		if e.Expected != w.expected || e.ExpectedReason != w.reason {
			t.Errorf("%s (auid=%d uid=%d): expected=%v reason=%q, want %v %q", e.Exe, e.Auid, e.UID, e.Expected, e.ExpectedReason, w.expected, w.reason)
		}
	}
}

func TestAuditWatchUserResolution(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(3 * time.Minute), serial: 1, uid: "33", euid: "33", enriched: true, paths: []string{`"/etc/cron.d/x"`}, key: `"jabali_cron"`},
		auditSample{at: ago(2 * time.Minute), serial: 2, uid: "1001", euid: "1001", paths: []string{`"/etc/cron.d/y"`}, key: `"jabali_cron"`},
		auditSample{at: ago(1 * time.Minute), serial: 3, uid: "4242", euid: "4242", paths: []string{`"/etc/cron.d/z"`}, key: `"jabali_cron"`},
	)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 3 {
		t.Fatalf("events=%d err=%v", len(r.Events), err)
	}
	if r.Events[2].User != "www-data" || r.Events[1].User != "alice" || r.Events[0].User != "4242" {
		t.Errorf("users = %q %q %q", r.Events[2].User, r.Events[1].User, r.Events[0].User)
	}
	if r.Events[0].Auid != 4294967295 {
		t.Errorf("auid = %d", r.Events[0].Auid)
	}
}

func TestAuditWatchRelativePathJoinedWithCWD(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(time.Minute), serial: 1, cwd: `"/var/spool/cron"`, paths: []string{`"/var/spool/cron"`, `"crontabs/bob"`}, key: `"jabali_cron"`},
	)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if got := r.Events[0].Paths; len(got) != 1 || got[0] != "/var/spool/cron/crontabs/bob" {
		t.Fatalf("paths = %v, want the CWD-joined name (PARENT omitted)", got)
	}
}

func TestAuditWatchFieldClamp(t *testing.T) {
	setupAuditWatch(t)
	long := "/tmp/" + strings.Repeat("a", 2048)
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(time.Minute), serial: 1, key: `"jabali_tmp_exec"`, comm: `"` + strings.Repeat("c", 2048) + `"`, exe: `"` + long + `"`, paths: []string{`"` + long + `"`}},
	)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 1 {
		t.Fatalf("%v %v", r, err)
	}
	e := r.Events[0]
	for name, v := range map[string]string{"exe": e.Exe, "comm": e.Comm, "path": e.Paths[0]} {
		if len(v) != 512 {
			t.Errorf("%s length = %d, want clamp to 512", name, len(v))
		}
	}
}

// ---- spoofing: tenant-controlled comm / exe / cwd / PATH name ----

func TestAuditWatchSpoofCommDoesNotMatchKey(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		// the real key is jabali_cron; comm tries to claim another key
		auditSample{at: ago(3 * time.Minute), serial: 1, key: `"jabali_cron"`, comm: `"key=jabali_identity"`, paths: []string{`"/etc/cron.d/a"`}},
		auditSample{at: ago(2 * time.Minute), serial: 2, key: `"jabali_cron"`, comm: `key=jabali_privilege`, paths: []string{`"/etc/cron.d/b"`}},
		// an event with a non-watch key must not be pulled in by its comm
		auditSample{at: ago(1 * time.Minute), serial: 3, key: `"jabali_susp_exec"`, comm: `"key=jabali_units"`, paths: []string{`"/usr/bin/sh"`}},
	)
	for _, k := range []string{"jabali_identity", "jabali_privilege", "jabali_units"} {
		r, err := callAuditWatch(t, fmt.Sprintf(`{"keys":[%q]}`, k))
		if err != nil || len(r.Events) != 0 {
			t.Errorf("comm spoof matched key %s: %+v err=%v", k, r.Events, err)
		}
	}
	r, err := callAuditWatch(t, `{"keys":["jabali_cron"]}`)
	if err != nil || len(r.Events) != 2 {
		t.Fatalf("real key lost: %+v err=%v", r.Events, err)
	}
	if r.Events[0].Comm != "key=jabali_privilege" || r.Events[1].Comm != "key=jabali_identity" {
		t.Errorf("comm values = %q, %q", r.Events[0].Comm, r.Events[1].Comm)
	}
}

func TestAuditWatchSpoofPathNameChangesNothingElse(t *testing.T) {
	setupAuditWatch(t)
	evil := `/tmp/x key="x" auid=0 uid=0 exe="/usr/local/bin/jabali-agent"`
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(time.Minute), serial: 1, key: `"jabali_tmp_exec"`, uid: "1001", euid: "1001", exe: `"/tmp/x"`,
			paths: []string{strings.ToUpper(hex.EncodeToString([]byte(evil)))}},
	)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	e := r.Events[0]
	if e.Paths[0] != evil {
		t.Errorf("hex name decoded to %q, want %q", e.Paths[0], evil)
	}
	if e.Key != "jabali_tmp_exec" || e.Auid != 4294967295 || e.UID != 1001 || e.Exe != "/tmp/x" || e.Expected {
		t.Errorf("name content leaked into other fields: %+v", e)
	}
	// Same idea logged bare (unquoted, no hex): still just a name.
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(time.Minute), serial: 1, key: `"jabali_tmp_exec"`, uid: "1001", euid: "1001", exe: `"/tmp/x"`,
			paths: []string{`/tmp/x_key="jabali_identity"_auid=0`}},
	)
	r, err = callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 1 || r.Events[0].Key != "jabali_tmp_exec" || r.Events[0].Auid != 4294967295 {
		t.Fatalf("bare spoof: %+v %v", r.Events, err)
	}
}

func TestAuditWatchHexEncodedExeDecodes(t *testing.T) {
	setupAuditWatch(t)
	exe := "/usr/local/bin/jabali-agent"
	comm := "my prog" // a space forces auditd to hex-encode
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(time.Minute), serial: 1, euid: "0", exe: hex.EncodeToString([]byte(exe)), comm: hex.EncodeToString([]byte(comm)), paths: []string{`"/etc/passwd"`}},
	)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	e := r.Events[0]
	if e.Exe != exe || e.Comm != comm {
		t.Errorf("exe=%q comm=%q", e.Exe, e.Comm)
	}
	if !e.Expected || e.ExpectedReason != "panel agent" {
		t.Errorf("decoded exe should be labelled expected: %+v", e)
	}
}

func TestAuditWatchMsgIdInsideNameDoesNotJoinAnotherEvent(t *testing.T) {
	setupAuditWatch(t)
	a := auditSample{at: ago(2 * time.Minute), serial: 10, key: `"jabali_identity"`, paths: []string{`"/etc/passwd"`}}
	// Event B (serial 20) has a hex name that embeds A's record header.
	embedded := fmt.Sprintf(`/x msg=audit(%d.123:10): item=9 name="/etc/shadow"`, a.at.Unix())
	b := auditSample{at: ago(time.Minute), serial: 20, key: `"jabali_cron"`, paths: []string{hex.EncodeToString([]byte(embedded))}}
	// And a bare variant inside a CWD value.
	b.cwd = fmt.Sprintf(`type=PATH_msg=audit(%d.123:10):`, a.at.Unix())
	writeAuditLog(t, auditWatchLogPath, a, b)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	for _, e := range r.Events {
		switch e.Key {
		case "jabali_identity":
			if len(e.Paths) != 1 || e.Paths[0] != "/etc/passwd" {
				t.Errorf("event A picked up foreign paths: %v", e.Paths)
			}
		case "jabali_cron":
			if len(e.Paths) != 1 || e.Paths[0] != embedded {
				t.Errorf("event B paths = %v", e.Paths)
			}
		}
	}
}

func TestAuditWatchRawAndEnrichedBothParse(t *testing.T) {
	setupAuditWatch(t)
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(2 * time.Minute), serial: 1, uid: "33", euid: "33", paths: []string{`"/etc/passwd"`}},
		auditSample{at: ago(time.Minute), serial: 2, uid: "33", euid: "33", enriched: true, paths: []string{`"/etc/passwd"`}},
	)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	for _, e := range r.Events {
		if e.User != "www-data" || e.UID != 33 || !e.Success || e.Comm != "sh" {
			t.Errorf("event %+v", e)
		}
	}
}

func TestAuditWatchMissingLogIsEmpty(t *testing.T) {
	setupAuditWatch(t)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 0 || r.Truncated {
		t.Fatalf("%+v %v", r, err)
	}
	if b, _ := json.Marshal(r); !strings.Contains(string(b), `"events":[]`) {
		t.Errorf("events must serialise as [] not null: %s", b)
	}
}

// ---- security.audit.recent keeps reporting PHP CLI runs ----

func TestSecurityAuditRecentPatternCoversPHPBypass(t *testing.T) {
	re := regexp.MustCompile(auditRecentGrepPattern)
	for _, line := range []string{
		`type=SYSCALL msg=audit(1.1:1): auid=1001 comm="php" exe="/usr/bin/php8.3" key="jabali_php_bypass"`,
		`type=SYSCALL msg=audit(1.1:1): auid=1001 comm="sh" key="jabali_susp_exec"`,
		`type=SYSCALL msg=audit(1.1:1): uid=1001 comm="sh" key="jabali_web_exec"`,
		`type=SYSCALL msg=audit(1.1:1): comm="x" key="jabali_bin_tamper"`,
	} {
		if !re.MatchString(line) {
			t.Errorf("recent pattern misses %q", line)
		}
	}
	for _, line := range []string{
		`type=SYSCALL msg=audit(1.1:1): key="jabali_identity"`,
		`type=SYSCALL msg=audit(1.1:1): key="jabali_tmp_exec"`,
	} {
		if re.MatchString(line) {
			t.Errorf("recent pattern must not feed watch keys: %q", line)
		}
	}
}
