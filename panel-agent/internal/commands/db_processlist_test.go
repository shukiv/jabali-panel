package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// stubPsql makes execCommandContext print stdout (a file, so quotes and tabs
// survive) and records the argument list of the call.
func stubPsql(t *testing.T, stdout string) *[]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "out.csv")
	if err := os.WriteFile(file, []byte(stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.CommandContext(ctx, "cat", file)
	}
	t.Cleanup(func() { execCommandContext = prev })
	return &got
}

func TestPostgresActivity_QueryTextCannotAddRows(t *testing.T) {
	forged := "select 1;\n999\tpostgres\tlocal\tpostgres\tactive\tx"
	stubPsql(t, "101,alice,local,appdb,idle,select 2\n"+
		"102,bob,10.0.0.5,appdb,active,\""+forged+"\"\n")

	res, err := dbPostgresActivityHandler(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	procs := res.(dbProcListResponse).Processes
	if len(procs) != 2 {
		t.Fatalf("want 2 processes, got %d: %+v", len(procs), procs)
	}
	for _, p := range procs {
		if p.ID == "999" {
			t.Fatalf("forged row appeared: %+v", p)
		}
	}
	if p := procs[1]; p.ID != "102" || p.User != "bob" || p.Info != forged {
		t.Fatalf("second row wrong: %+v", p)
	}
}

func TestPostgresActivity_UsesCSVOutput(t *testing.T) {
	args := stubPsql(t, "")
	if _, err := dbPostgresActivityHandler(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, a := range *args {
		has[a] = true
	}
	if !has["--csv"] || !has["-t"] {
		t.Fatalf("want --csv and -t in %v", *args)
	}
	for _, bad := range []string{"-F", "-A", "-XAtq"} {
		if has[bad] {
			t.Fatalf("unexpected %s in %v", bad, *args)
		}
	}
}

func TestPostgresActivity_MalformedOutputIsAnError(t *testing.T) {
	stubPsql(t, "101,alice,SECRETROWTEXT\n")
	_, err := dbPostgresActivityHandler(context.Background(), nil)
	if err == nil {
		t.Fatal("want error for a short row")
	}
	if strings.Contains(err.Error(), "SECRETROWTEXT") {
		t.Fatalf("error leaks row text: %v", err)
	}
}

func TestPostgresActivity_EmptyResult(t *testing.T) {
	stubPsql(t, "")
	res, err := dbPostgresActivityHandler(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	procs := res.(dbProcListResponse).Processes
	if procs == nil || len(procs) != 0 {
		t.Fatalf("want empty non-nil slice, got %#v", procs)
	}
	b, _ := json.Marshal(res)
	if string(b) != `{"processes":[]}` {
		t.Fatalf("json: %s", b)
	}
}
