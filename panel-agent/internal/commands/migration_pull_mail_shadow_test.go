package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const testMailShadowJob = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

func mailShadowTestWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func goodMailShadowParams() migrationPullMailShadowParams {
	return migrationPullMailShadowParams{
		JobID:      testMailShadowJob,
		Host:       "198.51.100.7",
		SSHUser:    "root",
		SecretPath: migrationSecretsBaseDir + "/" + testMailShadowJob + ".env",
		SrcAccount: "acct",
	}
}

func TestMailShadowParams_Accepted(t *testing.T) {
	p := goodMailShadowParams()
	home, user, secret, aerr := validateMailShadowParams(&p)
	if aerr != nil || home != "/home/acct" || user != "root" || secret != p.SecretPath {
		t.Fatalf("got home=%q user=%q secret=%q err=%v", home, user, secret, aerr)
	}
	p.SrcHome, p.SSHUser = "/home2/acct", ""
	if home, user, _, aerr = validateMailShadowParams(&p); aerr != nil || home != "/home2/acct" || user != "root" {
		t.Fatalf("/home2 home: got home=%q user=%q err=%v", home, user, aerr)
	}
}

func TestMailShadowParams_Refused(t *testing.T) {
	for name, mut := range map[string]func(*migrationPullMailShadowParams){
		"no job":             func(p *migrationPullMailShadowParams) { p.JobID = "" },
		"bad job":            func(p *migrationPullMailShadowParams) { p.JobID = "../x" },
		"host option":        func(p *migrationPullMailShadowParams) { p.Host = "-oProxyCommand=x" },
		"host space":         func(p *migrationPullMailShadowParams) { p.Host = "a b" },
		"ssh user option":    func(p *migrationPullMailShadowParams) { p.SSHUser = "-oProxyCommand=x" },
		"account slash":      func(p *migrationPullMailShadowParams) { p.SrcAccount = "a/b" },
		"account dotdot":     func(p *migrationPullMailShadowParams) { p.SrcAccount = ".." },
		"home outside /home": func(p *migrationPullMailShadowParams) { p.SrcHome = "/var/acct" },
		"home other account": func(p *migrationPullMailShadowParams) { p.SrcHome = "/home/other" },
		"home traversal":     func(p *migrationPullMailShadowParams) { p.SrcHome = "/home/x/../acct" },
		"home deeper":        func(p *migrationPullMailShadowParams) { p.SrcHome = "/home/acct/etc" },
		"secret other job": func(p *migrationPullMailShadowParams) {
			p.SecretPath = migrationSecretsBaseDir + "/01BX5ZZKBKACTAV9WEVGEMMVRZ.env"
		},
		"secret outside dir": func(p *migrationPullMailShadowParams) { p.SecretPath = "/etc/shadow" },
		"secret dotdot":      func(p *migrationPullMailShadowParams) { p.SecretPath = migrationSecretsBaseDir + "/../../shadow" },
	} {
		p := goodMailShadowParams()
		mut(&p)
		if _, _, _, aerr := validateMailShadowParams(&p); aerr == nil {
			t.Errorf("%s: accepted %+v", name, p)
		}
	}
}

// withMailShadowStaging points the verb at a temp staging root holding the
// job dir and returns the job dir.
func withMailShadowStaging(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	old := mailShadowStagingRoot
	mailShadowStagingRoot = root
	t.Cleanup(func() { mailShadowStagingRoot = old })
	job := filepath.Join(root, testMailShadowJob)
	if err := os.Mkdir(job, 0o700); err != nil {
		t.Fatal(err)
	}
	return job
}

func prepareMailShadowForTest(t *testing.T) (string, int, int) {
	t.Helper()
	jobFd, destFd, aerr := prepareMailShadowDir(testMailShadowJob)
	if aerr != nil {
		t.Fatal(aerr)
	}
	t.Cleanup(func() { unix.Close(jobFd); unix.Close(destFd) })
	return filepath.Join(mailShadowStagingRoot, testMailShadowJob, mailShadowDirName), jobFd, destFd
}

func withPrivateMailShadowStaging(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "restore-staging")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldEnsure, oldLoad := mailShadowRestoreStagingRoot, mailShadowEnsureRestoreStaging, mailShadowLoadTransport
	mailShadowRestoreStagingRoot = func() string { return root }
	mailShadowEnsureRestoreStaging = func() error { return nil }
	mailShadowLoadTransport = func(context.Context, string, string, int, string) (*migrationSSHTransport, *agentwire.AgentError) {
		return &migrationSSHTransport{}, nil
	}
	t.Cleanup(func() {
		mailShadowRestoreStagingRoot, mailShadowEnsureRestoreStaging, mailShadowLoadTransport = oldRoot, oldEnsure, oldLoad
	})
	return root
}

func TestEvictStaleMailShadowStages(t *testing.T) {
	root := withPrivateMailShadowStaging(t)
	old := filepath.Join(root, "mail-shadow-old-job")
	fresh := filepath.Join(root, "mail-shadow-new-job")
	for _, dir := range []string{old, fresh} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	evictStaleMailShadowStages()
	if _, err := os.Lstat(old); !os.IsNotExist(err) {
		t.Fatalf("stale stage still exists (err=%v)", err)
	}
	if fi, err := os.Lstat(fresh); err != nil || !fi.IsDir() {
		t.Fatalf("fresh stage missing or not a directory: info=%v err=%v", fi, err)
	}
}

func installMailShadowRsyncStub(t *testing.T, swap bool, outside string, fail bool) {
	t.Helper()
	old := execCommandContext
	execCommandContext = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		dest := strings.TrimSuffix(args[len(args)-1], string(os.PathSeparator))
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMailShadowRsyncStub$")
		cmd.Env = append(os.Environ(), "MAIL_SHADOW_STUB=1", "MAIL_SHADOW_DEST="+dest)
		if swap {
			jobPath := filepath.Join(mailShadowStagingRoot, testMailShadowJob)
			cmd.Env = append(cmd.Env, "MAIL_SHADOW_SWAP_JOB="+jobPath, "MAIL_SHADOW_OUTSIDE="+outside)
		}
		if fail {
			cmd.Env = append(cmd.Env, "MAIL_SHADOW_FAIL=1")
		}
		return cmd
	}
	t.Cleanup(func() { execCommandContext = old })
}

func TestMailShadowRsyncStub(t *testing.T) {
	if os.Getenv("MAIL_SHADOW_STUB") != "1" {
		return
	}
	if jobPath := os.Getenv("MAIL_SHADOW_SWAP_JOB"); jobPath != "" {
		if err := os.Rename(filepath.Join(jobPath, mailShadowDirName), filepath.Join(jobPath, "mail-shadow-saved")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(os.Getenv("MAIL_SHADOW_OUTSIDE"), filepath.Join(jobPath, mailShadowDirName)); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("MAIL_SHADOW_FAIL") == "1" {
		os.Exit(19)
	}
	dest := os.Getenv("MAIL_SHADOW_DEST")
	if err := os.MkdirAll(filepath.Join(dest, "a.example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "a.example", "shadow"), []byte("box:hash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPullMailShadowHandler_DescriptorHandoffAndSwap(t *testing.T) {
	for _, tc := range []struct {
		name              string
		fail, fillOutside bool
	}{
		{name: "swap empty outside"},
		{name: "swap populated outside", fillOutside: true},
		{name: "failed run cleans private staging", fail: true, fillOutside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := withMailShadowStaging(t)
			privateRoot := withPrivateMailShadowStaging(t)
			outside := t.TempDir()
			if tc.fillOutside {
				mailShadowTestWrite(t, filepath.Join(outside, "keep", "shadow"), "untouched")
				mailShadowTestWrite(t, filepath.Join(outside, "nested", "subdir", "file"), "also untouched")
			}
			installMailShadowRsyncStub(t, true, outside, tc.fail)
			raw, _ := json.Marshal(goodMailShadowParams())
			_, err := migrationPullMailShadowHandler(context.Background(), raw)
			if tc.fail {
				if err == nil {
					t.Fatal("expected rsync error")
				}
				if _, statErr := os.Lstat(filepath.Join(outside, "a.example", "shadow")); !os.IsNotExist(statErr) {
					t.Fatalf("outside received copied file: %v", statErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.fillOutside {
				for _, path := range []string{filepath.Join(outside, "keep", "shadow"), filepath.Join(outside, "nested", "subdir", "file")} {
					if _, statErr := os.Stat(path); statErr != nil {
						t.Fatalf("outside entry %s changed: %v", path, statErr)
					}
				}
				if entries, readErr := os.ReadDir(outside); readErr != nil || len(entries) != 2 {
					t.Fatalf("outside entries = %v, %v", entries, readErr)
				}
			}
			if tc.fail {
				entries, readErr := os.ReadDir(privateRoot)
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("private staging remains: %v %v", entries, readErr)
				}
				if fi, statErr := os.Lstat(filepath.Join(job, mailShadowDirName)); statErr != nil || fi.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("replacement name changed after failure: %v %v", fi, statErr)
				}
				return
			}
			copied := filepath.Join(job, "mail-shadow-saved", "a.example", "shadow")
			if got, readErr := os.ReadFile(copied); readErr != nil || string(got) != "box:hash\n" {
				t.Fatalf("copied result = %q, %v", got, readErr)
			}
			if _, statErr := os.Lstat(filepath.Join(outside, "a.example", "shadow")); !os.IsNotExist(statErr) {
				t.Fatalf("outside received copied file: %v", statErr)
			}
			entries, readErr := os.ReadDir(privateRoot)
			if readErr != nil || len(entries) != 0 {
				t.Fatalf("private staging remains: %v %v", entries, readErr)
			}
		})
	}
}

func TestPullMailShadowHandler_HappyPathModesAndOwner(t *testing.T) {
	job := withMailShadowStaging(t)
	privateRoot := withPrivateMailShadowStaging(t)
	installMailShadowRsyncStub(t, false, "", false)
	var calls []struct {
		name     string
		uid, gid int
	}
	old := mailShadowFchownat
	mailShadowFchownat = func(fd int, name string, uid, gid, flags int) error {
		if flags&unix.AT_SYMLINK_NOFOLLOW == 0 {
			t.Errorf("chown %s without no-follow", name)
		}
		calls = append(calls, struct {
			name     string
			uid, gid int
		}{name, uid, gid})
		return nil
	}
	t.Cleanup(func() { mailShadowFchownat = old })
	if _, err := migrationPullMailShadowHandler(context.Background(), mustMailShadowJSON(t)); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(job, mailShadowDirName)
	for path, mode := range map[string]os.FileMode{dest: 0o700, filepath.Join(dest, "a.example"): 0o700, filepath.Join(dest, "a.example", "shadow"): 0o600} {
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode().Perm() != mode {
			t.Fatalf("%s mode = %v, %v; want %o", path, fi, err, mode)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dest, "a.example", "shadow")); err != nil || string(got) != "box:hash\n" {
		t.Fatalf("content = %q, %v", got, err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(job, &st); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 {
		t.Fatalf("chown calls = %+v", calls)
	}
	for _, call := range calls {
		if call.uid != int(st.Uid) || call.gid != int(st.Gid) {
			t.Fatalf("chown %s to %d:%d; want %d:%d", call.name, call.uid, call.gid, st.Uid, st.Gid)
		}
	}
	if entries, err := os.ReadDir(privateRoot); err != nil || len(entries) != 0 {
		t.Fatalf("private staging remains: %v %v", entries, err)
	}
}

func mustMailShadowJSON(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(goodMailShadowParams())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPrepareMailShadowDir_RefusesDeeperStaleTree(t *testing.T) {
	job := withMailShadowStaging(t)
	mailShadowTestWrite(t, filepath.Join(job, mailShadowDirName, "a.example", "sub", "shadow"), "x")
	if _, _, err := prepareMailShadowDir(testMailShadowJob); err == nil {
		t.Fatal("deeper stale tree accepted")
	}
	if _, err := os.Stat(filepath.Join(job, mailShadowDirName, "a.example", "sub", "shadow")); err != nil {
		t.Fatalf("deeper stale tree changed: %v", err)
	}
}

func TestPrepareMailShadowDir_FreshAndStale(t *testing.T) {
	job := withMailShadowStaging(t)
	dest, _, _ := prepareMailShadowForTest(t)
	if dest != filepath.Join(job, mailShadowDirName) {
		t.Fatalf("dest=%q", dest)
	}
	if fi, err := os.Lstat(dest); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("mail-shadow not a 0700 dir: %v %v", fi, err)
	}
	// An earlier run's file must not survive a re-run.
	mailShadowTestWrite(t, filepath.Join(dest, "old.example", "shadow"), "x")
	_, _, _ = prepareMailShadowForTest(t)
	if _, err := os.Lstat(filepath.Join(dest, "old.example")); !os.IsNotExist(err) {
		t.Fatalf("stale entry survived: %v", err)
	}
}

func TestPrepareMailShadowDir_RefusesSymlinkOrFile(t *testing.T) {
	job := withMailShadowStaging(t)
	target := t.TempDir()
	mailShadowTestWrite(t, filepath.Join(target, "keep"), "x")
	if err := os.Symlink(target, filepath.Join(job, mailShadowDirName)); err != nil {
		t.Fatal(err)
	}
	if _, _, aerr := prepareMailShadowDir(testMailShadowJob); aerr == nil {
		t.Fatal("symlinked mail-shadow accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "keep")); err != nil {
		t.Fatalf("symlink target touched: %v", err)
	}

	if err := os.Remove(filepath.Join(job, mailShadowDirName)); err != nil {
		t.Fatal(err)
	}
	mailShadowTestWrite(t, filepath.Join(job, mailShadowDirName), "x")
	if _, _, aerr := prepareMailShadowDir(testMailShadowJob); aerr == nil {
		t.Fatal("mail-shadow as a regular file accepted")
	}
}

func TestPrepareMailShadowDir_RefusesMissingOrSymlinkedJobDir(t *testing.T) {
	job := withMailShadowStaging(t)
	if _, _, aerr := prepareMailShadowDir("01BX5ZZKBKACTAV9WEVGEMMVRZ"); aerr == nil {
		t.Fatal("missing job dir accepted")
	}
	if err := os.Remove(job); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), job); err != nil {
		t.Fatal(err)
	}
	if _, _, aerr := prepareMailShadowDir(testMailShadowJob); aerr == nil {
		t.Fatal("symlinked job dir accepted")
	}
}

// The filters themselves, run through a real (local) rsync: only real
// <domain>/shadow files one level down come over. A symlinked domain dir or
// shadow file on the source copies nothing.
func TestMailShadowFilters_LocalRsyncCopiesOnlyRealShadowFiles(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	src, dst := t.TempDir(), t.TempDir()
	outside := t.TempDir()
	mailShadowTestWrite(t, filepath.Join(outside, "shadow"), "outside:hash\n")
	mailShadowTestWrite(t, filepath.Join(src, "a.example", "shadow"), "box:hash\n")
	mailShadowTestWrite(t, filepath.Join(src, "a.example", "passwd"), "box:x\n")
	mailShadowTestWrite(t, filepath.Join(src, "deep.example", "sub", "shadow"), "x\n")
	mailShadowTestWrite(t, filepath.Join(src, "toplevel"), "x\n")
	if err := os.Symlink(outside, filepath.Join(src, "linkdir.example")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "linkfile.example"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "shadow"), filepath.Join(src, "linkfile.example", "shadow")); err != nil {
		t.Fatal(err)
	}

	args := append(mailShadowFilterArgs(), src+"/", dst+"/")
	if out, err := exec.Command("rsync", args...).CombinedOutput(); err != nil {
		t.Fatalf("rsync: %v: %s", err, out)
	}

	walk := func() (files, dirs []string) {
		_ = filepath.Walk(dst, func(p string, fi os.FileInfo, err error) error {
			if err != nil || p == dst {
				return nil
			}
			rel := strings.TrimPrefix(p, dst+"/")
			if fi.IsDir() {
				dirs = append(dirs, rel)
			} else {
				files = append(files, rel) // includes symlinks (Walk uses Lstat)
			}
			return nil
		})
		return files, dirs
	}
	// rsync alone: the only non-directory it writes is the real shadow file.
	// (A dir whose shadow was a skipped symlink can be left empty; -m does
	// not prune it. No content and no link comes over.)
	if files, _ := walk(); !reflect.DeepEqual(files, []string{"a.example/shadow"}) {
		t.Fatalf("rsync copied %q, want only a.example/shadow", files)
	}
	// The pipeline as the verb runs it: rsync, then the sweep.
	if _, err := sweepMailShadowDir(dst); err != nil {
		t.Fatal(err)
	}
	if files, dirs := walk(); !reflect.DeepEqual(files, []string{"a.example/shadow"}) || !reflect.DeepEqual(dirs, []string{"a.example"}) {
		t.Fatalf("after sweep: files %q dirs %q", files, dirs)
	}
	if fi, _ := os.Lstat(filepath.Join(dst, "a.example", "shadow")); fi == nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("shadow not a 0600 regular file: %v", fi)
	}
}

func TestSweepMailShadowDir_KeepsOnlyShadowFiles(t *testing.T) {
	dst := t.TempDir()
	mailShadowTestWrite(t, filepath.Join(dst, "a.example", "shadow"), "box:hash\n")
	mailShadowTestWrite(t, filepath.Join(dst, "a.example", "passwd"), "x")
	mailShadowTestWrite(t, filepath.Join(dst, "stray"), "x")
	mailShadowTestWrite(t, filepath.Join(dst, "dirshadow.example", "shadow", "x"), "x")
	if err := os.MkdirAll(filepath.Join(dst, "empty.example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dst, "link.example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(dst, "link.example", "shadow")); err != nil {
		t.Fatal(err)
	}
	mailShadowTestWrite(t, filepath.Join(dst, "big.example", "shadow"), strings.Repeat("x", mailShadowMaxBytes+1))

	res, err := sweepMailShadowDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dst)
	if len(entries) != 1 || entries[0].Name() != "a.example" {
		t.Fatalf("left behind %v", entries)
	}
	sub, _ := os.ReadDir(filepath.Join(dst, "a.example"))
	if len(sub) != 1 || sub[0].Name() != "shadow" {
		t.Fatalf("a.example holds %v", sub)
	}
	if res.Domains != 1 || res.Files != 1 || res.Removed != 5 {
		t.Fatalf("counts %+v", res)
	}
}

// The reply carries counts and names only — never what a shadow file holds.
func TestMailShadowResult_CountsOnly(t *testing.T) {
	dst := t.TempDir()
	mailShadowTestWrite(t, filepath.Join(dst, "a.example", "shadow"), "box:$6$saltvalue$hashvalue:19000::::::\n")
	res, err := sweepMailShadowDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	res.Unreadable = []string{"b.example"}
	raw, _ := json.Marshal(res)
	for _, leak := range []string{"saltvalue", "hashvalue", "$6$", "box:"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("reply leaks %q: %s", leak, raw)
		}
	}
}

func TestMailShadowUnreadableDomains(t *testing.T) {
	out := strings.Join([]string{
		`rsync: opendir "/home/acct/etc/b.example" failed: Permission denied (13)`,
		`rsync: [sender] opendir "/home/acct/etc/c.example" failed: Permission denied (13)`,
		`rsync: [sender] send_files failed to open "/home/acct/etc/d.example/shadow": Permission denied (13)`,
		`rsync: opendir "/home/other/etc/x.example" failed: Permission denied (13)`,
		`rsync error: some files/attrs were not transferred (see previous errors) (code 23)`,
		`a.example/shadow`,
	}, "\n")
	got := mailShadowUnreadableDomains(out, "/home/acct/etc")
	if want := []string{"b.example", "c.example", "d.example"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := mailShadowUnreadableDomains("a.example/shadow\n", "/home/acct/etc"); got != nil {
		t.Fatalf("clean run: got %q", got)
	}
}

// The argv: account-run source side for a root login, the fixed filters, no
// option that would follow or recreate a symlink, and <home>/etc/ as source.
func TestMailShadowRsyncArgs(t *testing.T) {
	opt, msg := sourceRsyncPathOpt("root", "/home/acct", false, "/home/acct")
	if msg != "" {
		t.Fatal(msg)
	}
	args := mailShadowRsyncArgs(opt, "-p 22", "root@198.51.100.7", "/home/acct/etc", "/staging/job/mail-shadow")
	joined := strings.Join(args, " ")
	for _, banned := range []string{"-a", "-l", "-L", "-D", "--links", "--copy-links", "--copy-unsafe-links", "--devices", "--specials"} {
		for _, a := range args {
			if a == banned {
				t.Fatalf("argv carries %s: %q", banned, args)
			}
		}
	}
	for _, want := range []string{"--include=/*/", "--include=/*/shadow", "--exclude=*", "--max-size=1m", "--chmod=D0700,F0600", "runuser -u"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv lacks %q: %q", want, args)
		}
	}
	if n := len(args); args[n-2] != "root@198.51.100.7:/home/acct/etc/" || args[n-1] != "/staging/job/mail-shadow/" {
		t.Fatalf("src/dest = %q %q", args[n-2], args[n-1])
	}
}

// A run that fails after the dir was made (here: the secret file is not
// there) leaves no mail-shadow dir behind.
func TestPullMailShadowHandler_FailedRunLeavesNothing(t *testing.T) {
	job := withMailShadowStaging(t)
	raw, _ := json.Marshal(goodMailShadowParams())
	if _, err := migrationPullMailShadowHandler(context.Background(), raw); err == nil {
		t.Fatal("want an error without a secret file")
	}
	if _, err := os.Lstat(filepath.Join(job, mailShadowDirName)); !os.IsNotExist(err) {
		t.Fatalf("mail-shadow left behind: %v", err)
	}
}

// The panel (owner of the job dir) reads the copied files and removes the
// dir after the import, so the swept tree is handed to that owner: every
// domain dir and shadow file, then mail-shadow itself last.
func TestHandMailShadowToJobOwner(t *testing.T) {
	job := withMailShadowStaging(t)
	dest, jobFd, destFd := prepareMailShadowForTest(t)
	mailShadowTestWrite(t, filepath.Join(dest, "a.example", "shadow"), "x")
	mailShadowTestWrite(t, filepath.Join(dest, "b.example", "shadow"), "y")
	var st syscall.Stat_t
	if err := syscall.Stat(job, &st); err != nil {
		t.Fatal(err)
	}
	type call struct {
		name     string
		uid, gid int
		flags    int
	}
	var calls []call
	old := mailShadowFchownat
	mailShadowFchownat = func(dirfd int, name string, uid, gid, flags int) error {
		calls = append(calls, call{name, uid, gid, flags})
		return old(dirfd, name, uid, gid, flags)
	}
	t.Cleanup(func() { mailShadowFchownat = old })

	if err := handMailShadowToJobOwner(jobFd, destFd); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 5 {
		t.Fatalf("want 5 chowns (2 files, 2 dirs, mail-shadow), got %+v", calls)
	}
	got := map[string]int{}
	for _, c := range calls {
		if c.uid != int(st.Uid) || c.gid != int(st.Gid) {
			t.Fatalf("%s chowned to %d:%d, want the job dir's %d:%d", c.name, c.uid, c.gid, st.Uid, st.Gid)
		}
		if c.flags&unix.AT_SYMLINK_NOFOLLOW == 0 {
			t.Fatalf("%s chowned without AT_SYMLINK_NOFOLLOW", c.name)
		}
		got[c.name]++
	}
	if got["shadow"] != 2 || got["a.example"] != 1 || got["b.example"] != 1 {
		t.Fatalf("chowned %v", got)
	}
	if last := calls[len(calls)-1].name; last != "." {
		t.Fatalf("last chown %q, want held mail-shadow directory last", last)
	}
	for _, p := range []string{dest, filepath.Join(dest, "a.example"), filepath.Join(dest, "a.example", "shadow")} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if want := os.FileMode(0o700); fi.IsDir() && fi.Mode().Perm() != want {
			t.Fatalf("%s mode %v", p, fi.Mode().Perm())
		}
		if !fi.IsDir() && fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v", p, fi.Mode().Perm())
		}
	}
}

// A domain entry that is a symlink is not followed.
func TestHandMailShadowToJobOwner_RefusesSymlinkedDomainDir(t *testing.T) {
	withMailShadowStaging(t)
	dest, jobFd, destFd := prepareMailShadowForTest(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(dest, "a.example")); err != nil {
		t.Fatal(err)
	}
	if err := handMailShadowToJobOwner(jobFd, destFd); err == nil {
		t.Fatal("followed a symlinked domain dir")
	}
}

// reportJobDirOwner makes mailShadowFstat report uid for the job dir only.
func reportJobDirOwner(t *testing.T, job string, uid uint32) {
	t.Helper()
	var jst syscall.Stat_t
	if err := syscall.Stat(job, &jst); err != nil {
		t.Fatal(err)
	}
	old := mailShadowFstat
	mailShadowFstat = func(fd int, st *unix.Stat_t) error {
		if err := old(fd, st); err != nil {
			return err
		}
		if st.Ino == jst.Ino && st.Dev == jst.Dev {
			st.Uid = uid
		}
		return nil
	}
	t.Cleanup(func() { mailShadowFstat = old })
}

func recordMailShadowChowns(t *testing.T) *int {
	t.Helper()
	n := 0
	old := mailShadowFchownat
	mailShadowFchownat = func(dirfd int, name string, uid, gid, flags int) error {
		n++
		return old(dirfd, name, uid, gid, flags)
	}
	t.Cleanup(func() { mailShadowFchownat = old })
	return &n
}

// The hashes go to the job dir's owner, so that owner must be root or the
// staging root's owner (the panel). A job dir owned by any other uid is
// refused before anything is copied, and nothing is chowned.
func TestMailShadow_RefusesJobDirOwnedByAThirdUID(t *testing.T) {
	job := withMailShadowStaging(t)
	reportJobDirOwner(t, job, 4242)
	chowns := recordMailShadowChowns(t)

	if _, _, aerr := prepareMailShadowDir(testMailShadowJob); aerr == nil || !strings.Contains(aerr.Message, "uid 4242") {
		t.Fatalf("prepare: want a refusal naming uid 4242, got %v", aerr)
	}
	if _, err := os.Lstat(filepath.Join(job, mailShadowDirName)); !os.IsNotExist(err) {
		t.Fatalf("mail-shadow created for a third-uid job dir: %v", err)
	}

	// The hand-off checks again (the owner could change during the copy).
	mailShadowTestWrite(t, filepath.Join(job, mailShadowDirName, "a.example", "shadow"), "x")
	const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	rootFd, err := unix.Open(mailShadowStagingRoot, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(rootFd)
	jobFd, err := unix.Openat(rootFd, testMailShadowJob, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(jobFd)
	destFd, err := unix.Openat(jobFd, mailShadowDirName, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(destFd)
	if err := handMailShadowToJobOwner(jobFd, destFd); err == nil || !strings.Contains(err.Error(), "uid 4242") {
		t.Fatalf("hand-off: want a refusal naming uid 4242, got %v", err)
	}
	if *chowns != 0 {
		t.Fatalf("%d chown(s) for a third-uid job dir", *chowns)
	}
}

// Root-owned and staging-root-owned job dirs are accepted.
func TestMailShadow_AcceptsRootOrStagingRootOwner(t *testing.T) {
	for _, tc := range []struct {
		name string
		uid  func() uint32
	}{
		{"staging root's owner", func() uint32 { return uint32(os.Getuid()) }},
		{"root", func() uint32 { return 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := withMailShadowStaging(t)
			reportJobDirOwner(t, job, tc.uid())
			var gotUID []int
			old := mailShadowFchownat
			mailShadowFchownat = func(dirfd int, name string, uid, gid, flags int) error {
				gotUID = append(gotUID, uid)
				return nil // a non-root test cannot chown to root
			}
			t.Cleanup(func() { mailShadowFchownat = old })

			_, jobFd, destFd := prepareMailShadowForTest(t)
			mailShadowTestWrite(t, filepath.Join(job, mailShadowDirName, "a.example", "shadow"), "x")
			if err := handMailShadowToJobOwner(jobFd, destFd); err != nil {
				t.Fatal(err)
			}
			if len(gotUID) != 3 {
				t.Fatalf("chowns = %v", gotUID)
			}
			for _, u := range gotUID {
				if u != int(tc.uid()) {
					t.Fatalf("chowned to uid %d, want %d", u, tc.uid())
				}
			}
		})
	}
}
