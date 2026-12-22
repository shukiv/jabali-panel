package commands

import (
	"crypto/md5" // #nosec G501 -- test fixture checksum
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const repairULID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

func repairMD5(b []byte) string { h := md5.Sum(b); return hex.EncodeToString(h[:]) }

func repairAccountIDs() (uid, gid int) {
	// The handler rejects root as a tenant even when the agent runs as root.
	if os.Geteuid() == 0 {
		return 4242, 4242
	}
	return os.Geteuid(), os.Getegid()
}

func repairSetup(t *testing.T, files map[string]string) string {
	t.Helper()
	root := wpSite(t, files)
	prevRoot, prevLookup, prevChown, prevFchown := wpRepairQuarantineRoot, wpRepairLookupUser, wpRepairChown, wpRepairFchown
	prevHeldFchown := wpHeldFchown
	wpRepairQuarantineRoot = filepath.Join(t.TempDir(), "quarantine")
	uid, gid := repairAccountIDs()
	wpRepairLookupUser = func(string) (*user.User, error) {
		return &user.User{Username: "tu", Uid: strconv.Itoa(uid), Gid: strconv.Itoa(gid)}, nil
	}
	wpRepairChown = func(p string, _, _ int) error { return os.Chown(p, os.Getuid(), os.Getgid()) }
	wpRepairFchown = func(f *os.File, uid, gid int) error {
		if uid == 0 && gid == 0 { // Stand in for root on quarantine files only.
			return f.Chown(os.Getuid(), os.Getgid())
		}
		return f.Chown(uid, gid)
	}
	wpHeldFchown = func(f *os.File, uid, gid int) error {
		if uid == 0 && gid == 0 {
			return f.Chown(os.Getuid(), os.Getgid())
		}
		return f.Chown(uid, gid)
	}
	t.Cleanup(func() {
		wpRepairQuarantineRoot = prevRoot
		wpRepairLookupUser = prevLookup
		wpRepairChown = prevChown
		wpRepairFchown = prevFchown
		wpHeldFchown = prevHeldFchown
	})
	return root
}

func repairParams(root, p string, content []byte, expect string) agentwire.WPIntegrityRepairParams {
	return agentwire.WPIntegrityRepairParams{InstallPath: root, OSUser: "tu", RepairID: repairULID, Version: "7.2", Files: []agentwire.WPRepairFile{{Path: p, MD5: repairMD5(content), Expect: expect, Content: content}}}
}

func repairCall(t *testing.T, p agentwire.WPIntegrityRepairParams) (agentwire.WPIntegrityRepairReport, error) {
	t.Helper()
	got, err := callWP(t, wpIntegrityRepairHandler, p)
	if err != nil {
		return agentwire.WPIntegrityRepairReport{}, err
	}
	return got.(agentwire.WPIntegrityRepairReport), nil
}

func TestWPRepair_ReplacesAndQuarantinesOriginal(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/load.php": "old infected"})
	target := filepath.Join(root, "wp-includes/load.php")
	if err := os.Chmod(target, 0o4755); err != nil {
		t.Fatal(err)
	}
	want := []byte("official core")
	got, err := repairCall(t, repairParams(root, "wp-includes/load.php", want, agentwire.WPIssueModified))
	if err != nil {
		t.Fatal(err)
	}
	if got.Files[0].Outcome != agentwire.WPRepairReplaced {
		t.Fatalf("report %+v", got)
	}
	b, err := os.ReadFile(target)
	if err != nil || string(b) != string(want) {
		t.Fatalf("target %q %v", b, err)
	}
	st, err := os.Stat(target)
	if err != nil || st.Mode().Perm() != 0o644 || st.Mode()&os.ModeSetuid != 0 {
		t.Fatalf("mode %v %v", st, err)
	}
	base := filepath.Join(wpRepairQuarantineRoot, "tu", repairULID)
	for _, p := range []string{wpRepairQuarantineRoot, filepath.Join(wpRepairQuarantineRoot, "tu"), base, filepath.Join(base, "files"), filepath.Join(base, "files", "wp-includes")} {
		if st, e := os.Stat(p); e != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("quarantine directory %s mode/stat %v %v", p, st, e)
		}
	}
	old, err := os.ReadFile(filepath.Join(base, "files", "wp-includes/load.php"))
	if err != nil || string(old) != "old infected" {
		t.Fatalf("quarantine %q %v", old, err)
	}
	manifest, err := os.ReadFile(filepath.Join(base, "manifest.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if st, e := os.Stat(filepath.Join(base, "files", "wp-includes/load.php")); e != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("quarantined file mode/stat %v %v", st, e)
	}
	if st, e := os.Stat(filepath.Join(base, "manifest.jsonl")); e != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("manifest mode/stat %v %v", st, e)
	}
	var m wpRepairManifest
	if err = json.Unmarshal([]byte(strings.TrimSpace(string(manifest))), &m); err != nil {
		t.Fatal(err)
	}
	if m.Path != "wp-includes/load.php" || m.MD5 != repairMD5([]byte("old infected")) || m.Size != 12 {
		t.Fatalf("manifest %+v", m)
	}
}

func TestWPRepair_CreatedAndAlreadyOK(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/same.php": "official"})
	want := []byte("official")
	got, err := repairCall(t, repairParams(root, "wp-includes/deep/created.php", want, agentwire.WPIssueMissing))
	if err != nil || got.Files[0].Outcome != agentwire.WPRepairCreated {
		t.Fatalf("created %+v %v", got, err)
	}
	if b, e := os.ReadFile(filepath.Join(root, "wp-includes/deep/created.php")); e != nil || string(b) != "official" {
		t.Fatalf("file %q %v", b, e)
	}
	p := repairParams(root, "wp-includes/same.php", want, agentwire.WPIssueModified)
	before, _ := os.Stat(filepath.Join(root, "wp-includes/same.php"))
	got, err = repairCall(t, p)
	after, _ := os.Stat(filepath.Join(root, "wp-includes/same.php"))
	if err != nil || got.Files[0].Outcome != agentwire.WPRepairAlreadyOK || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("already ok %+v %v", got, err)
	}
	if _, e := os.Stat(filepath.Join(wpRepairQuarantineRoot, "tu", repairULID)); !os.IsNotExist(e) {
		t.Fatalf("unexpected quarantine entry: %v", e)
	}
}

func TestWPRepair_QuarantineLimit(t *testing.T) {
	const firstPath = "wp-includes/first.php"
	const refusedPath = "wp-includes/refused.php"
	const smallerPath = "wp-includes/smaller.php"
	const createdPath = "wp-includes/created.php"
	const replacement = "official"
	large := strings.Repeat("a", 2<<10)
	small := strings.Repeat("b", 1<<10)

	for _, separateCalls := range []bool{false, true} {
		name := "same_call"
		if separateCalls {
			name = "later_call"
		}
		t.Run(name, func(t *testing.T) {
			root := repairSetup(t, map[string]string{
				"wp-includes/version.php": versionPHP,
				firstPath:                 large,
				refusedPath:               large,
				smallerPath:               small,
			})
			previousLimit := wpRepairMaxQuarantineBytes
			wpRepairMaxQuarantineBytes = 3 << 10
			t.Cleanup(func() { wpRepairMaxQuarantineBytes = previousLimit })

			p := repairParams(root, firstPath, []byte(replacement), agentwire.WPIssueModified)
			var results []agentwire.WPRepairFileResult
			if separateCalls {
				report, err := repairCall(t, p)
				if err != nil {
					t.Fatal(err)
				}
				results = append(results, report.Files...)
				p.Files = nil
			}
			p.Files = append(p.Files,
				repairParams(root, refusedPath, []byte(replacement), agentwire.WPIssueModified).Files[0],
				repairParams(root, smallerPath, []byte(replacement), agentwire.WPIssueModified).Files[0],
				repairParams(root, createdPath, []byte(replacement), agentwire.WPIssueMissing).Files[0],
			)
			report, err := repairCall(t, p)
			if err != nil {
				t.Fatal(err)
			}
			results = append(results, report.Files...)
			want := []struct {
				result  agentwire.WPRepairFileResult
				content string
			}{
				{agentwire.WPRepairFileResult{Path: firstPath, Outcome: agentwire.WPRepairReplaced}, replacement},
				{agentwire.WPRepairFileResult{Path: refusedPath, Outcome: agentwire.WPRepairRefused, Reason: "quarantine_limit"}, large},
				{agentwire.WPRepairFileResult{Path: smallerPath, Outcome: agentwire.WPRepairReplaced}, replacement},
				{agentwire.WPRepairFileResult{Path: createdPath, Outcome: agentwire.WPRepairCreated}, replacement},
			}
			if len(results) != len(want) {
				t.Fatalf("got %d results, want %d", len(results), len(want))
			}
			for i, w := range want {
				if results[i] != w.result {
					t.Errorf("result %+v, want %+v", results[i], w.result)
				}
				b, err := os.ReadFile(filepath.Join(root, w.result.Path))
				if err != nil || string(b) != w.content {
					t.Errorf("%s: unexpected content (%d bytes), read error %v", w.result.Path, len(b), err)
				}
			}
			base := filepath.Join(wpRepairQuarantineRoot, p.OSUser, p.RepairID, "files")
			if _, err := os.Lstat(filepath.Join(base, refusedPath)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("refused file was quarantined: %v", err)
			}
		})
	}
}

func TestWPRepair_RejectsRootUIDOrGID(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/load.php": "old"})
	target := filepath.Join(root, "wp-includes/load.php")
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, uid, gid string }{
		{name: "root uid", uid: "0", gid: current.Gid},
		{name: "root gid", uid: current.Uid, gid: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wpRepairLookupUser = func(string) (*user.User, error) { return &user.User{Username: "tu", Uid: tc.uid, Gid: tc.gid}, nil }
			_, err := repairCall(t, repairParams(root, "wp-includes/load.php", []byte("official"), agentwire.WPIssueModified))
			var agentErr *agentwire.AgentError
			if !errors.As(err, &agentErr) || agentErr.Code != agentwire.CodeInvalidArgument {
				t.Fatalf("wanted invalid argument, got %v", err)
			}
			if b, e := os.ReadFile(target); e != nil || string(b) != "old" {
				t.Fatalf("target changed: %q %v", b, e)
			}
			if _, e := os.Lstat(wpRepairQuarantineRoot); !os.IsNotExist(e) {
				t.Fatalf("quarantine was created: %v", e)
			}
		})
	}
}

func TestWPRepair_QuarantineRefusesNestedSymlink(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/load.php": "old"})
	outside := t.TempDir()
	base := filepath.Join(wpRepairQuarantineRoot, "tu", repairULID)
	if err := os.MkdirAll(filepath.Join(base, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "files", "wp-includes")); err != nil {
		t.Fatal(err)
	}
	got, err := repairCall(t, repairParams(root, "wp-includes/load.php", []byte("official"), agentwire.WPIssueModified))
	if err != nil || got.Files[0].Reason != agentwire.WPRepairQuarantineFailed {
		t.Fatalf("report %+v err %v", got, err)
	}
	if b, e := os.ReadFile(filepath.Join(root, "wp-includes/load.php")); e != nil || string(b) != "old" {
		t.Fatalf("original changed: %q %v", b, e)
	}
	entries, e := os.ReadDir(outside)
	if e != nil {
		t.Fatal(e)
	}
	if len(entries) != 0 {
		t.Fatalf("wrote outside quarantine: %v", entries)
	}
}

func TestWPRepair_RefusalsAndChangedState(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "index.php": "unchanged", "wp-includes/missing-expected.php": ""})
	files := []agentwire.WPRepairFile{
		{Path: "wp-config.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: "wp-content/plugins/x.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: ".htaccess", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: "wp-includes/.user.ini", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: "../x.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: "/etc/x.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: "wp-admin/../wp-config.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: "wp-includes/no.php", MD5: repairMD5([]byte("new")), Expect: "unexpected", Content: []byte("new")},
		{Path: "index.php", MD5: strings.Repeat("0", 32), Expect: agentwire.WPIssueModified, Content: []byte("new")},
		{Path: "wp-includes/gone.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")},
	}
	files = append(files, agentwire.WPRepairFile{Path: "bad\x00path.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueModified, Content: []byte("new")})
	files = append(files, agentwire.WPRepairFile{Path: "index.php", MD5: repairMD5([]byte("new")), Expect: agentwire.WPIssueMissing, Content: []byte("new")})
	p := agentwire.WPIntegrityRepairParams{InstallPath: root, OSUser: "tu", RepairID: repairULID, Version: "7.2", Files: files}
	got, err := repairCall(t, p)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range got.Files {
		if r.Reason != agentwire.WPRepairNotAllowed {
			if i == 8 && r.Reason == agentwire.WPRepairChecksumMismatch {
				continue
			}
			if i == 9 && r.Reason == agentwire.WPRepairChanged {
				continue
			}
			if i == 11 && r.Reason == agentwire.WPRepairChanged {
				continue
			}
			t.Errorf("file %q reason %q", r.Path, r.Reason)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "index.php")); string(b) != "unchanged" {
		t.Fatal("refused target changed")
	}
}

func TestWPRepair_VersionFallbackAndWholeCallChecks(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/version-copy.php": "old"})
	want := []byte("official")
	p := repairParams(root, "wp-includes/version-copy.php", want, agentwire.WPIssueModified)
	p.Version = "old"
	if _, err := callWP(t, wpIntegrityRepairHandler, repairMustJSON(t, p)); err == nil {
		t.Fatal("version mismatch accepted")
	}
	p = repairParams(root, "index.php", want, agentwire.WPIssueMissing)
	p.Locale = "de_DE"
	if _, err := callWP(t, wpIntegrityRepairHandler, repairMustJSON(t, p)); err == nil {
		t.Fatal("locale mismatch accepted")
	}
	p = repairParams(root, "wp-includes/version.php", []byte(versionPHP+"// official\n"), agentwire.WPIssueModified)
	p.CoreLocaleFallback = true
	got, err := repairCall(t, p)
	if err != nil || got.Files[0].Reason != agentwire.WPRepairNotAllowed {
		t.Fatalf("fallback %+v %v", got, err)
	}
	p.CoreLocaleFallback = false
	got, err = repairCall(t, p)
	if err != nil || got.Files[0].Outcome != agentwire.WPRepairReplaced {
		t.Fatalf("version.php allowed without fallback: %+v %v", got, err)
	}
	for _, id := range []string{"../x", "01arz3ndektsv4rrffq69g5fav", "01ARZ3NDEKTSV4RRFFQ69G5FA"} {
		p = repairParams(root, "index.php", want, agentwire.WPIssueMissing)
		p.RepairID = id
		if _, err := callWP(t, wpIntegrityRepairHandler, repairMustJSON(t, p)); err == nil {
			t.Errorf("accepted ID %q", id)
		}
	}
	p = repairParams(root, "index.php", want, agentwire.WPIssueMissing)
	p.Files = make([]agentwire.WPRepairFile, 2)
	for i := range p.Files {
		p.Files[i] = agentwire.WPRepairFile{Content: make([]byte, 3<<20)}
	}
	if _, err := callWP(t, wpIntegrityRepairHandler, repairMustJSON(t, p)); err == nil {
		t.Fatal("accepted over 5 MiB batch")
	}
}

func TestWPRepair_ParentSymlinkAndTooLarge(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
	outside := t.TempDir()
	_ = os.Symlink(outside, filepath.Join(root, "wp-admin"))
	got, err := repairCall(t, repairParams(root, "wp-admin/evil.php", []byte("official"), agentwire.WPIssueMissing))
	if err != nil || got.Files[0].Reason != agentwire.WPRepairUnsafePath {
		t.Fatalf("parent symlink %+v %v", got, err)
	}
	large := make([]byte, wpRepairMaxFileBytes+1)
	p := repairParams(root, "wp-includes/large.php", large, agentwire.WPIssueMissing)
	got, err = repairCall(t, p)
	if err != nil || got.Files[0].Reason != agentwire.WPRepairTooLarge {
		t.Fatalf("large file %+v %v", got, err)
	}
	largeTarget := filepath.Join(root, "wp-includes", "huge.php")
	f, e := os.Create(largeTarget)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Truncate(wpRepairMaxOriginalBytes + 1); e != nil {
		_ = f.Close()
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	got, err = repairCall(t, repairParams(root, "wp-includes/huge.php", []byte("official"), agentwire.WPIssueModified))
	if err != nil || got.Files[0].Reason != agentwire.WPRepairTooLarge {
		t.Fatalf("large original %+v %v", got, err)
	}
}

func repairMustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func TestWPRepair_SymlinkAndFIFORefusals(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
	outside := filepath.Join(t.TempDir(), "outside.php")
	_ = os.WriteFile(outside, []byte("keep"), 0o644)
	_ = os.Symlink(outside, filepath.Join(root, "wp-includes/link.php"))
	if err := syscall.Mkfifo(filepath.Join(root, "wp-includes/fifo.php"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"wp-includes/link.php", "wp-includes/fifo.php"} {
		got, err := repairCall(t, repairParams(root, p, []byte("official"), agentwire.WPIssueModified))
		if err != nil || got.Files[0].Reason != agentwire.WPRepairNotRegular {
			t.Fatalf("%s: %+v %v", p, got, err)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatal("outside symlink target changed")
	}
}

func TestWPRepair_PrunesExpiredULIDs(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
	u := filepath.Join(wpRepairQuarantineRoot, "tu")
	old := filepath.Join(u, "01ARZ3NDEKTSV4RRFFQ69G5FAW")
	recent := filepath.Join(u, "01ARZ3NDEKTSV4RRFFQ69G5FAX")
	other := filepath.Join(u, "keep-me")
	for _, p := range []string{old, recent, other} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(old, time.Now().Add(-31*24*time.Hour), time.Now().Add(-31*24*time.Hour))
	_ = os.Chtimes(recent, time.Now().Add(-24*time.Hour), time.Now().Add(-24*time.Hour))
	_, err := repairCall(t, repairParams(root, "index.php", []byte("x"), agentwire.WPIssueMissing))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old} {
		if _, e := os.Stat(p); !os.IsNotExist(e) {
			t.Errorf("old folder retained: %v", e)
		}
	}
	for _, p := range []string{recent, other} {
		if _, e := os.Stat(p); e != nil {
			t.Errorf("folder removed: %s %v", p, e)
		}
	}
}

func TestWPRepair_NoTemporaryFiles(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/a.php": "old"})
	_, err := repairCall(t, repairParams(root, "wp-includes/a.php", []byte("new"), agentwire.WPIssueModified))
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e == nil && strings.HasPrefix(d.Name(), ".jabali-repair-") {
			t.Errorf("left temporary file %s", p)
		}
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
}

func repairOtherGroup(t *testing.T) int {
	t.Helper()
	if os.Geteuid() == 0 {
		return 4343
	}
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g != os.Getegid() {
			return g
		}
	}
	return -1
}

func repairStubWWWDataGID(t *testing.T, gid int) {
	t.Helper()
	prev := wwwDataGID
	wwwDataGID = func() int { return gid }
	t.Cleanup(func() { wwwDataGID = prev })
}

func checkRepairDir(t *testing.T, p string, uid, gid int, mode uint32) {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		t.Fatalf("%s is not a folder", p)
	}
	if int(st.Uid) != uid || (gid >= 0 && int(st.Gid) != gid) || st.Mode&0o7777 != mode {
		t.Errorf("%s has %d:%d mode %#o, want %d:%d mode %#o", p, st.Uid, st.Gid, st.Mode&0o7777, uid, gid, mode)
	}
}

func repairMissing(t *testing.T, root, rel string) {
	t.Helper()
	got, err := repairCall(t, repairParams(root, rel, []byte("official"), agentwire.WPIssueMissing))
	if err != nil || len(got.Files) != 1 || got.Files[0].Outcome != agentwire.WPRepairCreated {
		t.Fatalf("repair %s: %+v %v", rel, got, err)
	}
	if b, e := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); e != nil || string(b) != "official" {
		t.Fatalf("file %s: %q %v", rel, b, e)
	}
}

func TestWPRepair_MissingFileLeavesExistingFolderAlone(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
	other := repairOtherGroup(t)
	css := filepath.Join(root, "wp-admin", "css")
	if err := os.MkdirAll(css, 0o755); err != nil {
		t.Fatal(err)
	}
	// On a single-group runner we can still check uid and mode. Only check
	// group preservation when we can assign a distinct group first.
	if other >= 0 {
		if err := os.Chown(css, -1, other); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(css, 0o750); err != nil {
		t.Fatal(err)
	}
	repairMissing(t, root, "wp-admin/css/x.css")
	checkRepairDir(t, css, os.Geteuid(), other, 0o750)
}

func TestWPRepair_MissingFoldersUnderWWWDataFolder(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
	other := repairOtherGroup(t)
	if other < 0 {
		t.Skip("the test user has no second group it can give a folder")
	}
	repairStubWWWDataGID(t, other)
	inc := filepath.Join(root, "wp-includes")
	if err := os.Chown(inc, -1, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inc, 0o755|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	repairMissing(t, root, "wp-includes/a/b/c.php")
	uid, _ := repairAccountIDs()
	for _, dir := range []string{"a", "a/b"} {
		checkRepairDir(t, filepath.Join(inc, dir), uid, other, 0o755|syscall.S_ISGID)
	}
}

func TestWPRepair_MissingFoldersUnderAccountFolder(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
	uid, gid := repairAccountIDs()
	repairStubWWWDataGID(t, gid+1)
	inc := filepath.Join(root, "wp-includes")
	if err := os.Chown(inc, -1, gid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inc, 0o755); err != nil {
		t.Fatal(err)
	}
	// The agent's umask must not narrow a created folder. No test of these
	// files runs in parallel, so the process umask is safe to change here.
	prev := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(prev) })
	repairMissing(t, root, "wp-includes/a/b/c.php")
	for _, dir := range []string{"a", "a/b"} {
		checkRepairDir(t, filepath.Join(inc, dir), uid, gid, 0o755)
	}
}

func TestWPRepair_MissingFileBehindFolderSymlink(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
	elsewhere := filepath.Join(root, "wp-admin", "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(root, "wp-admin", "css")); err != nil {
		t.Fatal(err)
	}
	got, err := repairCall(t, repairParams(root, "wp-admin/css/deep/x.css", []byte("official"), agentwire.WPIssueMissing))
	if err != nil || len(got.Files) != 1 || got.Files[0].Outcome != agentwire.WPRepairRefused || got.Files[0].Reason != agentwire.WPRepairUnsafePath {
		t.Fatalf("symlinked folder %+v %v", got, err)
	}
	if entries, e := os.ReadDir(elsewhere); e != nil || len(entries) != 0 {
		t.Fatalf("the link's target was written to: %v %v", entries, e)
	}
}

func TestWPRepair_RefusesSwappedFolder(t *testing.T) {
	root := repairSetup(t, map[string]string{
		"wp-includes/version.php":  versionPHP,
		"wp-includes/sibling/keep": "untouched",
	})
	inc := filepath.Join(root, "wp-includes")
	if err := os.Chmod(filepath.Join(inc, "sibling"), 0o700); err != nil {
		t.Fatal(err)
	}
	prev := wpRepairAfterMkdir
	t.Cleanup(func() { wpRepairAfterMkdir = prev })
	wpRepairAfterMkdir = func(parent int, name string) {
		if err := unix.Renameat(parent, name, parent, "aside"); err != nil {
			t.Fatal(err)
		}
		if err := unix.Renameat(parent, "sibling", parent, name); err != nil {
			t.Fatal(err)
		}
	}
	got, err := repairCall(t, repairParams(root, "wp-includes/new/x.php", []byte("official"), agentwire.WPIssueMissing))
	if err != nil || len(got.Files) != 1 || got.Files[0].Outcome != agentwire.WPRepairRefused || got.Files[0].Reason != agentwire.WPRepairUnsafePath {
		t.Errorf("swapped folder: %+v %v", got, err)
	}
	dst := filepath.Join(inc, "new")
	checkRepairDir(t, dst, os.Geteuid(), os.Getegid(), 0o700)
	if entries, err := os.ReadDir(dst); err != nil || len(entries) != 1 || entries[0].Name() != "keep" {
		t.Errorf("unexpected contents after repair: %v %v", entries, err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "keep")); err != nil || string(b) != "untouched" {
		t.Errorf("existing file changed: %q %v", b, err)
	}
}

func TestWPRepair_MissingFolderOwnershipRequests(t *testing.T) {
	type request struct {
		path     string
		uid, gid int
	}
	uid, gid := repairAccountIDs()
	// Distinct IDs let a single-group runner detect either wrong group choice.
	parentGID := os.Getegid()
	accountGID := parentGID + 2
	for _, tc := range []struct {
		name    string
		wwwGID  int
		wantGID int
		setgid  bool
	}{
		{"www-data", parentGID, parentGID, true},
		{"account", parentGID + 1, accountGID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP})
			repairStubWWWDataGID(t, tc.wwwGID)
			parent := filepath.Join(root, "wp-includes")
			mode := os.FileMode(0o750)
			wantMode := uint32(0o755)
			if tc.setgid {
				mode |= os.ModeSetgid
				wantMode |= syscall.S_ISGID
			}
			if err := os.Chmod(parent, mode); err != nil {
				t.Fatal(err)
			}
			lookup, chown := wpRepairLookupUser, wpRepairFchown
			var calls []request
			wpRepairFchown = func(f *os.File, uid, gid int) error {
				calls = append(calls, request{f.Name(), uid, gid})
				checkRepairDir(t, f.Name(), os.Geteuid(), parentGID, wantMode)
				// Stop before the file write would need the synthetic account group.
				return syscall.EPERM
			}
			repairMissing(t, root, "wp-includes/existing-parent.php")
			if len(calls) != 0 {
				t.Fatalf("fchown on an existing folder: %v", calls)
			}
			checkRepairDir(t, parent, os.Geteuid(), parentGID, 0o750|wantMode&syscall.S_ISGID)

			wpRepairLookupUser = func(string) (*user.User, error) {
				return &user.User{Username: "tu", Uid: strconv.Itoa(uid), Gid: strconv.Itoa(accountGID)}, nil
			}
			got, err := repairCall(t, repairParams(root, "wp-includes/new/x.php", []byte("official"), agentwire.WPIssueMissing))
			child := filepath.Join(parent, "new")
			want := request{child, uid, tc.wantGID}
			if len(calls) != 1 || calls[0] != want {
				t.Errorf("fchown calls = %v, want only %v", calls, want)
			}
			if err != nil || len(got.Files) != 1 || got.Files[0].Outcome != agentwire.WPRepairRefused || got.Files[0].Reason != agentwire.WPRepairChanged {
				t.Errorf("failed folder chown: %+v %v", got, err)
			}
			checkRepairDir(t, parent, os.Geteuid(), parentGID, 0o750|wantMode&syscall.S_ISGID)
			if _, err := os.Lstat(child); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("failed chown left a directory: %v", err)
			}

			// Retry with real account IDs so the chown and file write can succeed.
			wpRepairLookupUser, wpRepairFchown = lookup, chown
			repairMissing(t, root, "wp-includes/new/x.php")
			retryGID := gid
			if tc.wwwGID == parentGID {
				retryGID = parentGID
			}
			checkRepairDir(t, child, uid, retryGID, wantMode)
		})
	}
}

func TestWPRepair_MissingFileBehindInvalidFolder(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-admin/css": "keep"})
	for _, tc := range []struct{ path, reason string }{
		{"wp-admin/css/deep/x.css", agentwire.WPRepairUnsafePath},
		{"wp-admin/new/../../../outside/x.css", agentwire.WPRepairNotAllowed},
	} {
		got, err := repairCall(t, repairParams(root, tc.path, []byte("official"), agentwire.WPIssueMissing))
		if err != nil || len(got.Files) != 1 || got.Files[0].Outcome != agentwire.WPRepairRefused || got.Files[0].Reason != tc.reason {
			t.Errorf("%s: %+v %v", tc.path, got, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "wp-admin/css")); err != nil || string(b) != "keep" {
		t.Errorf("file in the way changed: %q %v", b, err)
	}
	for _, p := range []string{filepath.Join(root, "wp-admin/new"), filepath.Join(root, "../outside")} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected no folder at %s, got %v", p, err)
		}
	}
}

// The file's folder is moved away and a relative symlink to another folder of
// the install is put in its place, after the folder was opened: nothing may
// be written through the link.
func TestWPRepair_FolderSwappedForARelativeSymlink(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/sub/a.php": "old", "wp-includes/other/keep.php": "keep"})
	inc := filepath.Join(root, "wp-includes")
	prev := wpHeldBeforeSwap
	t.Cleanup(func() { wpHeldBeforeSwap = prev })
	done := false
	wpHeldBeforeSwap = func() {
		if done {
			return
		}
		done = true
		if err := os.Rename(filepath.Join(inc, "sub"), filepath.Join(inc, "moved")); err != nil {
			t.Error(err)
		}
		if err := os.Symlink("other", filepath.Join(inc, "sub")); err != nil {
			t.Error(err)
		}
	}
	got, err := repairCall(t, repairParams(root, "wp-includes/sub/a.php", []byte("official"), agentwire.WPIssueModified))
	if err != nil || got.Files[0].Outcome != agentwire.WPRepairRefused || got.Files[0].Reason != agentwire.WPRepairUnsafePath {
		t.Fatalf("want refused with unsafe_path, got %+v %v", got, err)
	}
	for dir, want := range map[string]string{"other": "keep.php", "moved": "a.php"} {
		entries, err := os.ReadDir(filepath.Join(inc, dir))
		if err != nil || len(entries) != 1 || entries[0].Name() != want {
			t.Errorf("%s must hold only %s, found %v (%v)", dir, want, entries, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(inc, "moved", "a.php")); string(b) != "old" {
		t.Errorf("file = %q", b)
	}
}

// A file rewritten in place with the same size and its mtime set back still
// counts as changed: the account can set mtime but not ctime.
func TestWPHeldSame_CtimChanged(t *testing.T) {
	dirPath := t.TempDir()
	name := "target.txt"
	content := []byte("original")
	if err := os.WriteFile(filepath.Join(dirPath, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(dirPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	_, seen, err := wpHeldRead(dir, name, -1, int64(len(content)))
	if err != nil || seen == nil {
		t.Fatalf("wpHeldRead: %v %v", seen, err)
	}

	rewrite := []byte("changed!")
	if len(rewrite) != len(content) {
		t.Fatal("rewrite must be the same length")
	}

	time.Sleep(10 * time.Millisecond)

	if err := os.WriteFile(filepath.Join(dirPath, name), rewrite, 0o644); err != nil {
		t.Fatal(err)
	}

	var now unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &now, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		t.Fatal(err)
	}
	if seen.Ctim == now.Ctim {
		t.Fatal("ctime did not change after rewrite: the filesystem resolution is too coarse for this test")
	}

	atime := time.Unix(seen.Atim.Sec, seen.Atim.Nsec)
	mtime := time.Unix(seen.Mtim.Sec, seen.Mtim.Nsec)
	if err := os.Chtimes(filepath.Join(dirPath, name), atime, mtime); err != nil {
		t.Fatal(err)
	}

	if err := wpHeldSame(dir, name, seen, nil); !errors.Is(err, errWPHeldChanged) {
		t.Fatalf("wpHeldSame after rewrite + mtime restore: want errWPHeldChanged, got %v", err)
	}
}

// A missing core file is not created through a folder that is a symlink, even
// one that stays inside the install.
func TestWPRepair_MissingFileUnderARelativeSymlink(t *testing.T) {
	root := repairSetup(t, map[string]string{"wp-includes/version.php": versionPHP, "wp-includes/other/keep.php": "keep"})
	inc := filepath.Join(root, "wp-includes")
	if err := os.Symlink("other", filepath.Join(inc, "sub")); err != nil {
		t.Fatal(err)
	}
	got, err := repairCall(t, repairParams(root, "wp-includes/sub/new.php", []byte("official"), agentwire.WPIssueMissing))
	if err != nil || got.Files[0].Reason != agentwire.WPRepairUnsafePath {
		t.Fatalf("want refused with unsafe_path, got %+v %v", got, err)
	}
	if entries, err := os.ReadDir(filepath.Join(inc, "other")); err != nil || len(entries) != 1 {
		t.Errorf("a file was written through the symlink: %v (%v)", entries, err)
	}
}
