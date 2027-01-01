package main

import (
	"encoding/base64"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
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

// The worker jail is --exec's, except the start directory and `--args <fd>`
// (the spec's env, on a memfd) after the fixed --setenv list, then `--` and
// the argv. No env value is on the command line.
func TestExecSpec_BwrapArgvForSpec(t *testing.T) {
	t.Setenv("TERM", "")
	t.Setenv("LANG", "C.UTF-8")
	spec := execspec.Spec{
		V:       1,
		Argv:    []string{"php", "artisan", "queue:work"},
		Env:     map[string]string{"ZED": "z-value-1", "APP_ENV": "production-value-2", "DB_PASSWORD": "hunter2 = secret"},
		Workdir: "/home/alice/app",
	}
	got := buildSpecBwrapArgv("alice", "/home/alice", 7, 8, 9, "/bin/bash", false, spec)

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
		"--args", "9",
		"--",
		"php", "artisan", "queue:work",
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spec argv:\n got %q\nwant %q", got, want)
	}
	joined := strings.Join(got, "\x00")
	for _, v := range spec.Env {
		if strings.Contains(joined, v) {
			t.Errorf("env value %q is in bwrap's argv", v)
		}
	}
	// The home bind stays the home, whatever the workdir.
	if !strings.Contains(strings.Join(got, " "), "--bind /home/alice /home/alice --chdir /home/alice/app") {
		t.Errorf("bind/chdir wrong: %q", got)
	}

	// No env: no --args.
	spec.Env = nil
	got = buildSpecBwrapArgv("alice", "/home/alice", 7, 8, -1, "/bin/bash", false, spec)
	if strings.Contains(strings.Join(got, " "), "--args") {
		t.Errorf("--args without env: %q", got)
	}
	if got[len(got)-4] != "--" {
		t.Errorf("argv must follow `--`: %q", got[len(got)-5:])
	}
}

// The --args data is one NUL-separated --setenv triple per entry, in name
// order; values keep spaces, "=" and quotes, and 8 KiB round-trips.
func TestExecSpec_EnvArgsData(t *testing.T) {
	big := strings.Repeat("v", 8192)
	env := map[string]string{"ZED": "z", "APP_ENV": "a b=c 'q' \"d\"", "BIG": big, "EMPTY": ""}
	got, err := envArgsData(env)
	if err != nil {
		t.Fatal(err)
	}
	want := "--setenv\x00APP_ENV\x00a b=c 'q' \"d\"\x00" +
		"--setenv\x00BIG\x00" + big + "\x00" +
		"--setenv\x00EMPTY\x00\x00" +
		"--setenv\x00ZED\x00z\x00"
	if string(got) != want {
		t.Fatalf("args data = %q\nwant %q", got, want)
	}
	// Parsed the way bwrap does (split on NUL), it gives back the env.
	parts := strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00")
	if len(parts)%3 != 0 {
		t.Fatalf("not triples: %q", parts)
	}
	back := map[string]string{}
	for i := 0; i < len(parts); i += 3 {
		if parts[i] != "--setenv" {
			t.Fatalf("part %d = %q", i, parts[i])
		}
		back[parts[i+1]] = parts[i+2]
	}
	if !reflect.DeepEqual(back, env) {
		t.Fatalf("round trip = %q, want %q", back, env)
	}
	// A NUL would smuggle extra bwrap options in.
	for _, bad := range []map[string]string{{"A": "x\x00--bind\x00/\x00/"}, {"A\x00B": "x"}} {
		if _, err := envArgsData(bad); err == nil {
			t.Errorf("NUL accepted: %q", bad)
		}
	}
}

// The memfd holds the data from offset 0, larger than a pipe buffer, and
// survives exec only once clearCloexec ran.
func TestExecSpec_EnvArgsFD(t *testing.T) {
	data := []byte(strings.Repeat("--setenv\x00A\x00"+strings.Repeat("x", 8000)+"\x00", 10)) // ~80 KiB
	f, err := envArgsFD(data)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	flags, _, errno := syscallFcntlGetFD(f.Fd())
	if errno != 0 {
		t.Fatalf("fcntl getfd: %v", errno)
	}
	if flags&1 == 0 {
		t.Error("memfd made without FD_CLOEXEC")
	}
	if err := clearCloexec(f.Fd()); err != nil {
		t.Fatal(err)
	}
	if flags, _, _ = syscallFcntlGetFD(f.Fd()); flags&1 != 0 {
		t.Error("FD_CLOEXEC still set after clearCloexec")
	}
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Errorf("memfd content differs (%d bytes, want %d)", len(got), len(data))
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

	t.Setenv(execspec.EnvVar, raw)
	got, err := execSpecPreflight(nil, 1001, fakeLookup("/home/alice"))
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
		{"extra arg", []string{"x"}, 1001, raw, true, fakeLookup("/home/alice"), "cron index"},
		{"extra args", []string{"--", "sh"}, 1001, raw, true, fakeLookup("/home/alice"), "cron index"},
		{"var unset", nil, 1001, "", false, fakeLookup("/home/alice"), "not set"},
		{"var empty", nil, 1001, "", true, fakeLookup("/home/alice"), "parse spec"},
		{"base64 garbage", nil, 1001, "%%%", true, fakeLookup("/home/alice"), "base64"},
		{"workdir in another home", nil, 1001, otherHome, true, fakeLookup("/home/alice"), "inside the account's home"},
		{"user lookup fails", nil, 1001, raw, true, lookupErr, "resolve current user"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.have {
				t.Setenv(execspec.EnvVar, c.raw)
			}
			_, err := execSpecPreflight(c.extra, c.uid, c.lookup)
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
	t.Setenv(execspec.EnvVar, raw)
	if _, err := execSpecPreflight(nil, 1001, fakeLookup("/home/alice")); err == nil {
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

// run() sends --exec-spec to runExecSpec before the uid-0 and login
// branches: with an extra argument it is refused, never a login shell. (It
// returns before any exec.)
func TestExecSpec_RunRoutesExecSpecFirst(t *testing.T) {
	prev := os.Args
	t.Cleanup(func() { os.Args = prev })
	os.Args = []string{"jabali-ssh-shell", "--exec-spec", "extra"}
	err := run()
	if err == nil || !strings.HasPrefix(err.Error(), "exec-spec: ") {
		t.Fatalf("run() = %v, want an exec-spec: error", err)
	}
}

func TestCronExecSpecUsesSameJailAsExec(t *testing.T) {
	const home = "/home/alice"
	want := execspec.Spec{V: 1, Argv: []string{"php", home + "/task.php", "nightly"}, Workdir: home}
	t.Setenv(execspec.EnvVar, "unused")
	t.Setenv("JABALI_EXEC_SPEC_0", "unused")
	t.Setenv("JABALI_EXEC_SPEC_7", encodeSpec(t, want))
	got, err := execSpecPreflight([]string{"7"}, 1001, fakeLookup(home))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("spec = %+v, err = %v", got, err)
	}
	original := buildBwrapArgv("alice", home, 3, 4, "/bin/bash", true, want.Argv)
	indexed := buildSpecBwrapArgv("alice", home, 3, 4, -1, "/bin/bash", true, got)
	if !reflect.DeepEqual(indexed, original) {
		t.Fatalf("--exec-spec 7 = %q, want --exec argv %q", indexed, original)
	}
}

func TestCronExecSpecRefusals(t *testing.T) {
	const home = "/home/alice"
	raw := encodeSpec(t, execspec.Spec{V: 1, Argv: []string{"php"}, Workdir: home})
	for _, tc := range []struct {
		args   []string
		uid    int
		reason string
	}{
		{[]string{"100"}, 1001, "cron index"},
		{[]string{"a"}, 1001, "cron index"},
		{[]string{"1", "2"}, 1001, "cron index"},
		{[]string{"7"}, 0, "root"},
	} {
		t.Setenv("JABALI_EXEC_SPEC_"+tc.args[0], raw)
		t.Setenv("JABALI_HTTP_TRIGGER_URL_0", "unused")
		t.Setenv("JABALI_ROOT_CRON_other", "unused")
		_, err := execSpecPreflight(tc.args, tc.uid, fakeLookup(home))
		if err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("args %q uid %d: %v", tc.args, tc.uid, err)
		}
		checkCronEnvCleared(t, os.Environ())
	}
}

func checkCronEnvCleared(t *testing.T, env []string) {
	t.Helper()
	for _, entry := range env {
		for _, prefix := range []string{"JABALI_EXEC_SPEC", "JABALI_HTTP_TRIGGER_URL", "JABALI_ROOT_CRON"} {
			if strings.HasPrefix(entry, prefix) {
				t.Fatalf("%s command variable still set", prefix)
			}
		}
	}
}

func TestCronExecRootLine(t *testing.T) {
	const line = "php /root/nightly.php"
	t.Setenv("JABALI_ROOT_CRON_0", base64.StdEncoding.EncodeToString([]byte(line)))
	for _, key := range []string{"JABALI_ROOT_CRON_1", "JABALI_EXEC_SPEC", "JABALI_EXEC_SPEC_12", "JABALI_HTTP_TRIGGER_URL_EXTRA"} {
		t.Setenv(key, "unused")
	}
	t.Setenv("CRON_TEST_KEEP", "yes")
	called := false
	err := runRootLine([]string{"0"}, 0, func(path string, argv, env []string) error {
		called = true
		if path != "/bin/sh" || !reflect.DeepEqual(argv, []string{"/bin/sh", "-c", line}) {
			t.Fatalf("exec %s %q", path, argv)
		}
		checkCronEnvCleared(t, env)
		if !strings.Contains(strings.Join(env, "\n"), "CRON_TEST_KEEP=yes") {
			t.Fatal("unrelated variable removed")
		}
		return nil
	})
	if !called || err != nil {
		t.Fatalf("called=%t err=%v", called, err)
	}
}

func TestCronExecRootLineRefusals(t *testing.T) {
	for _, tc := range []struct {
		uid  int
		args []string
		line string
	}{
		{1001, []string{"0"}, "php -v"},
		{0, nil, "php -v"},
		{0, []string{"100"}, "php -v"},
		{0, []string{"a"}, "php -v"},
		{0, []string{"0", "1"}, "php -v"},
		{0, []string{"0"}, ""},
		{0, []string{"0"}, "a\rb"},
		{0, []string{"0"}, "a\nb"},
		{0, []string{"0"}, "a\x00b"},
		{0, []string{"0"}, strings.Repeat("x", 4097)},
	} {
		t.Setenv("JABALI_ROOT_CRON_0", base64.StdEncoding.EncodeToString([]byte(tc.line)))
		err := runRootLine(tc.args, tc.uid, func(string, []string, []string) error {
			t.Fatal("unexpected exec")
			return nil
		})
		if err == nil {
			t.Fatal("invalid invocation accepted")
		}
		checkCronEnvCleared(t, os.Environ())
	}
}
