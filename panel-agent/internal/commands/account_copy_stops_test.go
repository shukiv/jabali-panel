package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// A copy into an account's home that stops on the account's disk quota, or
// stops responding, ends with a plain message for the admin, and running it
// again finishes it.

const (
	quotaOut = `rsync: [receiver] write failed on "/home/alice/big.bin": Disk quota exceeded (122)`
	stallOut = `rsync error: timeout in data send/receive (code 30) at io.c(248) [sender=3.5.0]`

	restoreQuotaStop = "The restore stopped because the account reached its disk quota. " +
		"Raise the account's disk quota or free some space, then run the restore again; files already restored are kept."
	restoreStall = "The restore stopped because the copy stopped responding. " +
		"Run the restore again; files already restored are kept."
	importQuotaStop = "The import stopped because the account reached its disk quota. " +
		"Raise the account's disk quota or free some space, then run the import again; files already copied are kept."
	importStall = "The import stopped because the copy stopped responding. " +
		"Run the import again; files already copied are kept."
)

// stopRsync makes every rsync (or sshpass running it) print out on stderr
// and exit with code; any other command succeeds.
func stopRsync(t *testing.T, out string, code int) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "rsync" || name == "sshpass" {
			return exec.CommandContext(ctx, "sh", "-c", `printf '%s\n' "$0" >&2; exit "$1"`, out, strconv.Itoa(code))
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func exitCode(code int) error {
	return exec.Command("sh", "-c", "exit "+strconv.Itoa(code)).Run()
}

func TestCopyStopped(t *testing.T) {
	bg := context.Background()
	expired, cancel := context.WithDeadline(bg, time.Now().Add(-time.Second))
	defer cancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		out  string
		want string
	}{
		{"quota, exit 23", bg, exitCode(23), quotaOut, restoreQuotaStop},
		{"quota, exit 11", bg, exitCode(11), quotaOut, restoreQuotaStop},
		{"rsync's own timeout", bg, exitCode(30), stallOut, restoreStall},
		{"the request's deadline", expired, errors.New("signal: killed"), "", restoreStall},
		{"another failure", bg, exitCode(23), `rsync: [sender] send_files failed to open "x": Permission denied (13)`, ""},
		{"no failure", bg, nil, quotaOut, ""},
	} {
		if got := copyStopped(c.ctx, c.err, []byte(c.out), "restore", "restored"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := copyStopped(bg, exitCode(23), []byte(quotaOut), "import", "copied"); got != importQuotaStop {
		t.Errorf("import: %q", got)
	}
}

func TestAccountRestore_QuotaStopIsExplained(t *testing.T) {
	me := currentUsername(t)
	home := filepath.Join(homesFixture(t), me)
	root := t.TempDir()
	mustWrite(t, filepath.Join(home, "index.html"), "live")
	mustWrite(t, filepath.Join(root, "home", "home", me, "index.html"), "from the backup")
	stopRsync(t, quotaOut, 23)
	stages := []backup.ManifestStage{{Name: backup.StageHome}}
	results := []backupRestoreStage{{Name: backup.StageHome, Status: backup.StageStatusOK}}

	applied, warnings := applyAccountRestore(context.Background(), root, me, backup.ManifestUser{Username: me}, stages, results, restoreEnforcement{})

	// The home stage fails with the explanation; the panel reports the
	// restore partial (or failed) and shows it.
	if results[0].Status != backup.StageStatusFailed || results[0].Error != restoreQuotaStop {
		t.Errorf("home stage %+v, want failed with the quota message", results[0])
	}
	if hasWarning(warnings, "home:") {
		t.Errorf("warnings %q repeat the stage's message", warnings)
	}
	if hasWarning(applied, "home →") {
		t.Errorf("a stopped copy is reported as applied: %q", applied)
	}
}

func TestSelectiveRestore_QuotaStopIsExplained(t *testing.T) {
	me := currentUsername(t)
	home := filepath.Join(homesFixture(t), me)
	staging := t.TempDir()
	mustWrite(t, filepath.Join(home, "index.html"), "live")
	mustWrite(t, filepath.Join(staging, "home", "home", me, "index.html"), "from the backup")
	stopRsync(t, quotaOut, 23)
	c := backup.New(backup.ResticConfig{Repo: "repo", PasswordFile: "pw", Runner: wholeHomeRestic{me}})

	if got := applySelectiveHome(context.Background(), staging, me, &backup.ManifestStage{SnapshotID: "5a1b2c3d4e5f"}, c); got != "home: "+restoreQuotaStop {
		t.Errorf("warning %q, want the quota message", got)
	}
}

func TestRestoreDomainFiles_StopsAreExplained(t *testing.T) {
	me := currentUsername(t)
	uid, gid := accountIDs(t, me)
	home := filepath.Join(homesFixture(t), me)
	if err := os.Mkdir(home, 0o750); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "staged") + "/"
	mustWrite(t, filepath.Join(src, "index.php"), "backup")
	for _, c := range []struct {
		out  string
		code int
		want string
	}{{quotaOut, 23, restoreQuotaStop}, {stallOut, 30, restoreStall}} {
		stopRsync(t, c.out, c.code)
		err := restoreDomainFiles(context.Background(), src, home, "example.com", uid, gid, true)
		if err == nil || err.Error() != c.want {
			t.Errorf("exit %d: %v, want %q", c.code, err, c.want)
		}
	}
}

func TestMigrationImportHome_QuotaStopIsExplained(t *testing.T) {
	src, _, _, _ := migrationImportFixture(t)
	stopRsync(t, quotaOut, 23)
	raw, _ := json.Marshal(map[string]any{"job_id": "job1", "src_dir": src, "dest_user": "alice"})

	_, err := migrationImportHomeHandler(context.Background(), raw)
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Message != importQuotaStop {
		t.Errorf("error %v, want the quota message", err)
	}
}

func TestRsyncRemoteHome_StopsAreExplained(t *testing.T) {
	raw, _, _ := pullFixture(t)

	stopRsync(t, quotaOut, 23)
	res, err := migrationRsyncRemoteHomeHandler(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if r := res.(migrationRsyncRemoteHomeResult); !r.Partial || len(r.Errors) == 0 || r.Errors[0] != importQuotaStop {
		t.Errorf("result %+v, want a partial pull led by the quota message", r)
	}

	stopRsync(t, stallOut, 30)
	_, err = migrationRsyncRemoteHomeHandler(context.Background(), raw)
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Message != importStall {
		t.Errorf("error %v, want the stall message", err)
	}
}

// rsync can end while its receiving side still holds the output open; the
// copy ends anyway, explained.
func TestRsyncIntoHome_EndsWhenTheReceivingSideHoldsTheOutput(t *testing.T) {
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", `sleep 30 & printf '%s\n' "$0" >&2; exit 30`, stallOut)
	}
	t.Cleanup(func() { execCommandContext = prev })

	start := time.Now()
	out, err := rsyncIntoHome(context.Background(), 1, 1, []string{"-aH"}, "/staged/", "/home/alice/")
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the copy took %v to end", took)
	}
	if got := copyStopped(context.Background(), err, out, "restore", "restored"); got != restoreStall {
		t.Errorf("%q (err %v, out %q), want the stall message", got, err, out)
	}
}

// What a stopped copy leaves is finished by running the same copy again:
// one stopped by a file it can't read (sender side: the rest is copied, the
// mirror's deletions are not made), and one stopped by a file it can't write
// (receiving side, as a full disk quota stops it: rsync removes its
// unfinished temporary file and exits).
func TestRsyncIntoHome_RunAgainFinishesAStoppedCopy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of mode 000")
	}
	for _, stop := range []string{"unreadable", "unwritable"} {
		t.Run(stop, func(t *testing.T) {
			realRsync(t)
			src := filepath.Join(t.TempDir(), "staged") + "/"
			mustWrite(t, filepath.Join(src, "a.txt"), "a")
			mustWrite(t, filepath.Join(src, "big.bin"), strings.Repeat("x", 64<<10))
			mustWrite(t, filepath.Join(src, "sub", "b.txt"), "bbbb")
			home := t.TempDir()
			mustWrite(t, filepath.Join(home, "extra.txt"), "added since")
			flags := []string{"-aH", "--delete", "--whole-file"}

			blocked := filepath.Join(src, "sub", "b.txt")
			run := execCommandContext
			if stop == "unreadable" {
				if err := os.Chmod(blocked, 0); err != nil {
					t.Fatal(err)
				}
			} else {
				// No file over a few KiB can be written: big.bin's write fails.
				execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
					return exec.CommandContext(ctx, "sh", append([]string{"-c", `trap '' XFSZ; ulimit -f 8; exec "$0" "$@"`, name}, args...)...)
				}
			}
			out, err := rsyncIntoHome(context.Background(), os.Getuid(), os.Getgid(), flags, src, home+"/")
			if err == nil {
				t.Fatalf("the first copy did not stop: %s", out)
			}
			execCommandContext = run
			if stop == "unwritable" {
				if _, err := os.Lstat(filepath.Join(home, "big.bin")); err == nil {
					t.Error("the stopped copy left a partial big.bin")
				}
				if left, _ := filepath.Glob(filepath.Join(home, ".big.bin.*")); len(left) > 0 {
					t.Errorf("the stopped copy left its temporary file %q", left)
				}
			}
			if err := os.Chmod(blocked, 0o644); err != nil {
				t.Fatal(err)
			}

			if out, err := rsyncIntoHome(context.Background(), os.Getuid(), os.Getgid(), flags, src, home+"/"); err != nil {
				t.Fatalf("run again: %v: %s", err, out)
			}
			var got []string
			_ = filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
				if err == nil && !fi.IsDir() {
					rel, _ := filepath.Rel(home, p)
					got = append(got, fmt.Sprintf("%s=%d", rel, fi.Size()))
				}
				return nil
			})
			if want := []string{"a.txt=1", fmt.Sprintf("big.bin=%d", 64<<10), "sub/b.txt=4"}; !slices.Equal(got, want) {
				t.Errorf("home holds %q after running again, want %q (first run: %s)", got, want, out)
			}
		})
	}
}

func TestRsyncIntoHome_IsBounded(t *testing.T) {
	var cmd *exec.Cmd
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd = exec.CommandContext(ctx, "true")
		return cmd
	}
	t.Cleanup(func() { execCommandContext = prev })

	if _, err := rsyncIntoHome(context.Background(), 1, 1, []string{"-aH"}, "/staged/", "/home/alice/"); err != nil {
		t.Fatal(err)
	}
	if cmd.WaitDelay <= 0 {
		t.Error("no bound on waiting for the receiving side's output")
	}
	if !slices.Contains(cmd.Env, "LC_ALL=C") {
		t.Errorf("env %q, want LC_ALL=C", cmd.Env)
	}
}

// An uploaded restore reports warnings only: a failed stage's explanation
// becomes one.
func TestFailedStageWarnings(t *testing.T) {
	got := failedStageWarnings([]backupRestoreStage{
		{Name: "db", Status: backup.StageStatusOK},
		{Name: "home", Status: backup.StageStatusFailed, Error: restoreQuotaStop},
		{Name: "mail", Status: backup.StageStatusSkipped},
	})
	if want := []string{"home: " + restoreQuotaStop}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}
