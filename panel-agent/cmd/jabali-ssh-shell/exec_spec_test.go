package main

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/execspec"
)

// mainExecArgvGolden is buildBwrapArgv's output for a --exec cron command as
// main built it before --exec-spec existed (TERM and LANG unset). The spec
// mode reuses the same builder, so this pins the --exec argv byte for byte.
var mainExecArgvGolden = []string{
	"bwrap",
	"--ro-bind", "/usr", "/usr",
	"--symlink", "usr/bin", "/bin",
	"--symlink", "usr/sbin", "/sbin",
	"--symlink", "usr/lib", "/lib",
	"--symlink", "usr/lib64", "/lib64",
	"--ro-bind-try", "/etc/ssl", "/etc/ssl",
	"--ro-bind-try", "/etc/ca-certificates", "/etc/ca-certificates",
	"--ro-bind-try", "/etc/ca-certificates.conf", "/etc/ca-certificates.conf",
	"--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf",
	"--ro-bind-try", "/etc/hosts", "/etc/hosts",
	"--ro-bind-try", "/etc/hostname", "/etc/hostname",
	"--ro-bind-try", "/etc/nsswitch.conf", "/etc/nsswitch.conf",
	"--ro-bind-try", "/etc/localtime", "/etc/localtime",
	"--ro-bind-try", "/etc/profile", "/etc/profile",
	"--ro-bind-try", "/etc/profile.d", "/etc/profile.d",
	"--ro-bind-try", "/etc/bash.bashrc", "/etc/bash.bashrc",
	"--ro-bind-try", "/etc/alternatives", "/etc/alternatives",
	"--ro-bind-try", "/etc/php", "/etc/php",
	"--ro-bind-try", "/opt/wp-cli", "/opt/wp-cli",
	"--ro-bind-try", "/etc/jabali/snuffleupagus", "/etc/jabali/snuffleupagus",
	"--ro-bind-data", "7", "/etc/passwd",
	"--ro-bind-data", "8", "/etc/group",
	"--proc", "/proc",
	"--dev", "/dev",
	"--tmpfs", "/tmp",
	"--tmpfs", "/run",
	"--tmpfs", "/var",
	"--symlink", "/run", "/var/run",
	"--ro-bind-try", "/run/mysqld/mysqld.sock", "/run/mysqld/mysqld.sock",
	"--ro-bind-try", "/run/redis/redis.sock", "/run/redis/redis.sock",
	"--bind", "/home/alice", "/home/alice",
	"--chdir", "/home/alice",
	"--unshare-all",
	"--share-net",
	"--die-with-parent",
	"--clearenv",
	"--setenv", "HOME", "/home/alice",
	"--setenv", "USER", "alice",
	"--setenv", "LOGNAME", "alice",
	"--setenv", "SHELL", "/bin/bash",
	"--setenv", "PATH", "/home/alice/.jabali/bin:/usr/local/bin:/usr/bin:/bin",
	"--setenv", "TERM", "xterm",
	"--",
	"php", "/home/alice/cron.php",
}

func TestExecSpec_ExecArgvUnchangedFromMain(t *testing.T) {
	t.Setenv("TERM", "")
	t.Setenv("LANG", "")
	got := buildBwrapArgv("alice", "/home/alice", 7, 8, "/bin/bash", false, []string{"php", "/home/alice/cron.php"})
	if !reflect.DeepEqual(got, mainExecArgvGolden) {
		t.Fatalf("--exec argv changed:\n got %q\nwant %q", got, mainExecArgvGolden)
	}
}

// The worker jail is --exec's, except the start directory and the spec's env,
// set after the fixed --setenv list in name order, then `--` and the argv.
func TestExecSpec_BwrapArgvForSpec(t *testing.T) {
	t.Setenv("TERM", "")
	t.Setenv("LANG", "C.UTF-8")
	spec := execspec.Spec{
		V:       1,
		Argv:    []string{"php", "artisan", "queue:work"},
		Env:     map[string]string{"ZED": "z", "APP_ENV": "production", "PATH": "/custom/bin"},
		Workdir: "/home/alice/app",
	}
	got := buildSpecBwrapArgv("alice", "/home/alice", 7, 8, "/bin/bash", false, spec)

	// Expected: the --exec golden with exactly these changes.
	dash := len(mainExecArgvGolden) - 3 // index of "--" before the golden's two-word argv
	if mainExecArgvGolden[dash] != "--" {
		t.Fatal("golden layout changed")
	}
	want := append([]string{}, mainExecArgvGolden[:dash]...)
	for i := range want {
		if want[i] == "--chdir" {
			want[i+1] = "/home/alice/app"
		}
	}
	want = append(want,
		"--setenv", "LANG", "C.UTF-8",
		"--setenv", "APP_ENV", "production",
		"--setenv", "PATH", "/custom/bin",
		"--setenv", "ZED", "z",
		"--",
		"php", "artisan", "queue:work",
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spec argv:\n got %q\nwant %q", got, want)
	}
	// The home bind stays the home, whatever the workdir.
	if !strings.Contains(strings.Join(got, " "), "--bind /home/alice /home/alice --chdir /home/alice/app") {
		t.Errorf("bind/chdir wrong: %q", got)
	}
}

func fakeLookup(home string) func() (string, int, int, string, error) {
	return func() (string, int, int, string, error) { return "alice", 1001, 1001, home, nil }
}

func encodeSpec(t *testing.T, s execspec.Spec) string {
	t.Helper()
	raw, err := execspec.Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestExecSpec_Preflight(t *testing.T) {
	valid := execspec.Spec{V: 1, Argv: []string{"php", "worker.php"}, Env: map[string]string{"A": "b"}, Workdir: "/home/alice/app"}
	raw := encodeSpec(t, valid)

	got, err := execSpecPreflight(nil, 1001, raw, true, fakeLookup("/home/alice"))
	if err != nil {
		t.Fatalf("valid spec refused: %v", err)
	}
	if !reflect.DeepEqual(got, valid) {
		t.Fatalf("spec = %+v, want %+v", got, valid)
	}

	lookupErr := func() (string, int, int, string, error) { return "", 0, 0, "", errors.New("no passwd entry") }
	otherHome := encodeSpec(t, execspec.Spec{V: 1, Argv: []string{"php"}, Workdir: "/home/bob"})
	for _, c := range []struct {
		name   string
		extra  []string
		uid    int
		raw    string
		have   bool
		lookup func() (string, int, int, string, error)
		want   string
	}{
		{"uid 0", nil, 0, raw, true, fakeLookup("/root"), "root"},
		{"extra arg", []string{"x"}, 1001, raw, true, fakeLookup("/home/alice"), "no arguments"},
		{"extra args", []string{"--", "sh"}, 1001, raw, true, fakeLookup("/home/alice"), "no arguments"},
		{"var unset", nil, 1001, "", false, fakeLookup("/home/alice"), "not set"},
		{"var empty", nil, 1001, "", true, fakeLookup("/home/alice"), "parse spec"},
		{"base64 garbage", nil, 1001, "%%%", true, fakeLookup("/home/alice"), "base64"},
		{"workdir in another home", nil, 1001, otherHome, true, fakeLookup("/home/alice"), "inside the account's home"},
		{"user lookup fails", nil, 1001, raw, true, lookupErr, "resolve current user"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := execSpecPreflight(c.extra, c.uid, c.raw, c.have, c.lookup)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one containing %q", err, c.want)
			}
		})
	}
}

// $HOME is never the home: the spec is checked against the passwd entry.
func TestExecSpec_PreflightIgnoresHOME(t *testing.T) {
	t.Setenv("HOME", "/home/bob")
	raw := encodeSpec(t, execspec.Spec{V: 1, Argv: []string{"php"}, Workdir: "/home/bob"})
	if _, err := execSpecPreflight(nil, 1001, raw, true, fakeLookup("/home/alice")); err == nil {
		t.Fatal("a workdir in $HOME but outside the passwd home passed")
	}
}

// runExecSpec unsets the variable before anything else and reports every
// error as one "exec-spec: <reason>" line. Only refused specs are used here:
// a valid one would exec bwrap.
func TestExecSpec_RunUnsetsVarAndPrefixesErrors(t *testing.T) {
	for _, c := range []struct {
		name  string
		extra []string
		raw   string
	}{
		{"extra args", []string{"x"}, encodeSpec(t, execspec.Spec{V: 1, Argv: []string{"php"}, Workdir: "/home/alice"})},
		{"garbage", nil, "not-base64!"},
		{"unknown field", nil, "eyJ2IjoxLCJ4IjoxfQ=="}, // {"v":1,"x":1}
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(execspec.EnvVar, c.raw)
			err := runExecSpec(c.extra)
			if err == nil || !strings.HasPrefix(err.Error(), "exec-spec: ") {
				t.Fatalf("err = %v, want an exec-spec: error", err)
			}
			if strings.Contains(err.Error(), "\n") {
				t.Errorf("error spans lines: %q", err)
			}
			if _, still := os.LookupEnv(execspec.EnvVar); still {
				t.Error("JABALI_EXEC_SPEC still set after runExecSpec")
			}
		})
	}
}
