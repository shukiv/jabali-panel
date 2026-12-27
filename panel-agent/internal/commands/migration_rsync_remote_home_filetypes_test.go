package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestRsyncRemoteHomeFileTypes(t *testing.T) {
	oldRoot, oldTransport, oldExec := homesRoot, loadRemoteHomeTransport, execCommand
	t.Cleanup(func() {
		homesRoot, loadRemoteHomeTransport, execCommand = oldRoot, oldTransport, oldExec
	})
	homesRoot = t.TempDir()
	home := tenantHomeDir("siteacct")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	loadRemoteHomeTransport = func(context.Context, string, string, int, string) (*migrationSSHTransport, *agentwire.AgentError) {
		return &migrationSSHTransport{}, nil
	}
	execCommand = func(name string, args ...string) *exec.Cmd {
		if name != "getent" {
			t.Fatalf("unexpected command %s", name)
		}
		// The test process's own ids: the handler hands the folders to this account.
		return exec.Command("echo", fmt.Sprintf("siteacct:x:%d:%d::/home/siteacct:/bin/sh", os.Getuid(), os.Getgid()))
	}
	const first = `skipping non-regular file "pipe"`
	const second = `skipping non-regular file "socket"`
	output := first + " \nNumber of files: 4\n" + second + "\n"
	for _, tc := range []struct {
		dest, output, exit string
		mail               bool
	}{
		{"public_html", output, "0", false},
		{"mail", output + "rsync: read failed\n", "23", true},
		{"mail/sub", strings.Repeat(first+strings.Repeat("x", 400)+"\n", 21), "0", true},
	} {
		t.Run(tc.dest, func(t *testing.T) {
			calls := recordExec(t)
			record := execCommandContext
			execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				cmd := record(ctx, name, args...)
				if name == "rsync" {
					return exec.CommandContext(ctx, "sh", "-c", `printf '%s' "$1"; exit "$2"`, "sh", tc.output, tc.exit)
				}
				return cmd
			}
			raw, err := json.Marshal(migrationRsyncRemoteHomeParams{
				JobID: testMailShadowJob, Host: "source.example.com", SrcAccount: "siteacct", SrcPath: "/home/siteacct",
				SecretPath: migrationSecretsBaseDir + "/" + testMailShadowJob + ".env",
				DestUser:   "siteacct", DestPath: filepath.Join(home, tc.dest),
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := migrationRsyncRemoteHomeHandler(t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			args := (*calls)[0]
			if args[0] != "rsync" || slices.Index(args, "--no-D") <= slices.Index(args, "-aH") || slices.Contains(args, "--no-links") != tc.mail {
				t.Errorf("unexpected rsync options: %q", args)
			}
			res := result.(migrationRsyncRemoteHomeResult)
			if tc.exit == "23" && (!res.Partial || !slices.Equal(res.Errors, []string{"rsync: read failed"})) {
				t.Errorf("missing partial copy details: %+v", res)
			}
			if tc.dest == "mail/sub" {
				if len(res.LeftOut) != 21 || len(res.LeftOut[0]) != 300 || res.LeftOut[20] != "... more" {
					t.Errorf("expected 20 bounded lines and a marker, got %d lines", len(res.LeftOut))
				}
			} else if !slices.Equal(res.LeftOut, []string{first, second}) {
				t.Errorf("left out = %q, want both skipped entries", res.LeftOut)
			}
		})
	}
}

func TestRsyncTypeArgs(t *testing.T) {
	const home = "/home/siteacct"
	for _, tc := range []struct {
		dest string
		want []string
	}{
		{"/public_html", []string{"--no-D"}},
		{"/mail", []string{"--no-D", "--no-links"}},
		{"/mail/x/y", []string{"--no-D", "--no-links"}},
		{"/mailx", []string{"--no-D"}},
		{"/domains/../mail/", []string{"--no-D", "--no-links"}},
	} {
		if got := rsyncTypeArgs(home+tc.dest, home); !slices.Equal(got, tc.want) {
			t.Errorf("rsyncTypeArgs(%q) = %q, want %q", tc.dest, got, tc.want)
		}
	}
}
