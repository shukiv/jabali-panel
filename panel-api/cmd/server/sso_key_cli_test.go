package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/config"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/logger"
)

// The CLI's sharedLog writes to stdout, which carries a command's result.
// Loading the SSO key put an INFO line there, so `jabali db sso --json`
// and the other --json commands that load the key printed a log line before
// their JSON and a parser rejected it.
func TestSSOKeyForCLI_KeepsStdoutClean(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "sso.key")
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	savedCfg, savedLog := sharedCfg, sharedLog
	t.Cleanup(func() { sharedCfg, sharedLog = savedCfg, savedLog })
	cfg := &config.Config{}
	cfg.SSO.KeyPath = keyPath
	sharedCfg = cfg
	var stdout bytes.Buffer
	sharedLog = logger.New(cfg.Log, &stdout) // as root.go wires it, with os.Stdout

	if ssoKeyForCLI() == nil {
		t.Fatal("ssoKeyForCLI() = nil for a valid key file")
	}
	if stdout.Len() != 0 {
		t.Fatalf("loading the SSO key wrote to stdout: %q", stdout.String())
	}
}
