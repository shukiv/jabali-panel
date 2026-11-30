package commands

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// A restic that exits without reading its stdin (destination dropped, auth
// refused, process killed) must fail that one database, not wedge the job.
// Before the fix the pump goroutine blocked writing into the io.Pipe nobody
// read any more and the dump blocked writing into the pump, so the call never
// returned: the account backup stayed "running" and kept its per-user slot,
// so every later run was refused until the agent restarted.
func TestDumpToRestic_ResticExitsEarly_FailsInsteadOfWedging(t *testing.T) {
	prevExec, prevExists := execCommandContext, systemDBExists
	t.Cleanup(func() { execCommandContext, systemDBExists = prevExec, prevExists })
	// An endless dump: only a stop from our side can end it. pg_dump runs
	// under sudo, so killing the direct child leaves the dump itself alive
	// and holding stdout and stderr; the postgres case mirrors that with a
	// shell whose child does the writing.
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "sudo" {
			return exec.CommandContext(ctx, "sh", "-c", "yes 'INSERT INTO t VALUES (1);'; true")
		}
		return exec.CommandContext(ctx, "yes", "INSERT INTO t VALUES (1);")
	}
	systemDBExists = func(context.Context, string) bool { return true }
	// A restic that fails at once without reading a byte of stdin.
	c := backup.New(backup.ResticConfig{Repo: "sftp:u@127.0.0.1:/r", PasswordFile: "/nonexistent", Bin: "false"})
	const job, user = "01HZZZZZZZZZZZZZZZZZZZZZZ1", "01HZZZZZZZZZZZZZZZZZZZZZZ2"

	cases := map[string]func() error{
		"mariadb": func() error {
			_, err := dumpOneDatabase(context.Background(), c, job, user, "", "db1")
			return err
		},
		"postgres": func() error {
			_, err := dumpOnePostgresDatabase(context.Background(), c, job, user, "", "db1")
			return err
		},
		"system": func() error {
			st := dumpOneSystemDB(context.Background(), c, job, "host", "", "jabali_panel")
			if st.Status != backup.StageStatusFailed {
				return nil
			}
			return errors.New(strings.Join(st.Warnings, "; "))
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- run() }()
			select {
			case err := <-done:
				// The restic failure is the cause; the dump's "signal: killed"
				// is only our own stop and must not hide it.
				if err == nil || !strings.HasPrefix(err.Error(), "restic backup --stdin") {
					t.Fatalf("want the restic failure, got %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("dump wedged after restic exited early")
			}
		})
	}
}
