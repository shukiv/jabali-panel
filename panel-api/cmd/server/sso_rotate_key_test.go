package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

func TestRotationRefusesActiveService(t *testing.T) {
	wasActive := rotateServiceActive
	rotateServiceActive = func() bool { return true }
	t.Cleanup(func() { rotateServiceActive = wasActive })
	if err := checkRotationService(false); err == nil || err.Error() != "stop jabali-panel first: systemctl stop jabali-panel" {
		t.Fatalf("active service error = %v", err)
	}
	if err := checkRotationService(true); err != nil {
		t.Fatalf("test override should bypass service check: %v", err)
	}
}

func TestRotateKeyInstall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sso.key")
	var old, next ssokey.Key
	for i := range old {
		old[i], next[i] = 7, 8
	}
	if err := os.WriteFile(path, old[:], 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := installRotatedKey(path, next)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, backup} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %o", p, info.Mode().Perm())
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(next[:]) {
		t.Error("key file does not contain new key")
	}
	got, err = os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(old[:]) {
		t.Error("backup does not contain old key")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("temporary key file remains: %v", entries)
	}
}

func TestRotateKeyHelpNoStaleInstructions(t *testing.T) {
	cmd := newSSORotateKeyCmd()
	if strings.Contains(cmd.Long, "SIGHUP") || strings.Contains(cmd.Long, "/etc/jabali/sso_key.txt") || !strings.Contains(cmd.Long, "head -c 32 /dev/urandom") {
		t.Fatalf("rotate-key help has stale key handling guidance: %s", cmd.Long)
	}
}

func TestUpdateHelpNamesGitHubReleaseSource(t *testing.T) {
	cmd := newUpdateCmd()
	usage := cmd.Flags().Lookup("from-source").Usage
	if strings.Contains(cmd.Long, "Gitea") || strings.Contains(usage, "Gitea") || !strings.Contains(usage, "the release tarball for the update channel (GitHub Releases)") {
		t.Fatalf("update help is stale: long=%q from-source=%q", cmd.Long, usage)
	}
}
