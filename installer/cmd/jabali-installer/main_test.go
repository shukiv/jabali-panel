package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeInstallSh writes a script that records its arguments and exits with code.
func fakeInstallSh(t *testing.T, code string) (script, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	script = filepath.Join(dir, "install.sh")
	body := "printf '%s\\n' \"$@\" > " + argsFile + "\nexit " + code + "\n"
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return script, argsFile
}

// GH #2612: the interactive installer checks the server before its first
// screen, and a failed check stops it with install.sh's exit code.
func TestRunPreflight(t *testing.T) {
	for _, tc := range []struct {
		code string
		want int
	}{
		{"0", 0},
		{"1", 1},  // a requirement is not met: stop
		{"64", 0}, // an install.sh without the flag: its own run still checks
	} {
		script, argsFile := fakeInstallSh(t, tc.code)
		if got := runPreflight(script); got != tc.want {
			t.Errorf("install.sh exits %s: runPreflight = %d, want %d", tc.code, got, tc.want)
		}
		args, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(args)) != "--preflight-only" {
			t.Errorf("install.sh got args %q, want --preflight-only", args)
		}
	}
}
