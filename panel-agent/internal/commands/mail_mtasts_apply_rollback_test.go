package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func mtaStsRollbackFixture(t *testing.T) (avail, enabled string, params json.RawMessage) {
	t.Helper()
	root := t.TempDir()
	origRoot, origAvail, origEnabl, origReload := mtaStsRoot, mtaStsSitesAvail, mtaStsSitesEnabl, nginxTestAndReload
	mtaStsRoot = filepath.Join(root, "www")
	mtaStsSitesAvail = filepath.Join(root, "avail")
	mtaStsSitesEnabl = filepath.Join(root, "enabled")
	nginxTestAndReload = func(context.Context) error { return errors.New("nginx: [emerg] test failed") }
	t.Cleanup(func() {
		mtaStsRoot, mtaStsSitesAvail, mtaStsSitesEnabl, nginxTestAndReload = origRoot, origAvail, origEnabl, origReload
	})
	for _, d := range []string{mtaStsSitesAvail, mtaStsSitesEnabl} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	params, _ = json.Marshal(mtaStsApplyParams{
		Domain: "example.test", MXHost: "mail.example.test", Mode: "testing", MaxAge: 604800,
		SSLCert: "/etc/letsencrypt/live/example.test/fullchain.pem",
		SSLKey:  "/etc/letsencrypt/live/example.test/privkey.pem",
	})
	return mtaStsSitesAvail, mtaStsSitesEnabl, params
}

// A failed nginx test must put the previous vhost back byte for byte.
func TestMTAStsApply_FailedNginxTestRestoresPreviousVhost(t *testing.T) {
	avail, _, params := mtaStsRollbackFixture(t)
	vhost := filepath.Join(avail, "example.test-mta-sts.conf")
	prev := []byte("# previous vhost\nserver { listen 443 ssl; }\n")
	if err := os.WriteFile(vhost, prev, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mailMTAStsApplyHandler(context.Background(), params); err == nil {
		t.Fatal("want the nginx error returned")
	}
	got, err := os.ReadFile(vhost)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(prev) {
		t.Fatalf("previous vhost not restored:\n%s", got)
	}
}

// With no previous vhost, a failed nginx test leaves no vhost and no link.
func TestMTAStsApply_FailedNginxTestLeavesNoNewVhost(t *testing.T) {
	avail, enabled, params := mtaStsRollbackFixture(t)
	if _, err := mailMTAStsApplyHandler(context.Background(), params); err == nil {
		t.Fatal("want the nginx error returned")
	}
	for _, p := range []string{filepath.Join(avail, "example.test-mta-sts.conf"), filepath.Join(enabled, "example.test-mta-sts.conf")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must not exist after a failed apply (err=%v)", p, err)
		}
	}
}

// mtaStsUnchangedFixture applies once with a counting nginx shim and returns
// the paths, the params and the reload counter.
func mtaStsUnchangedFixture(t *testing.T) (avail, enabled string, params json.RawMessage, reloads *int) {
	t.Helper()
	avail, enabled, params = mtaStsRollbackFixture(t)
	reloads = new(int)
	nginxTestAndReload = func(context.Context) error { *reloads++; return nil }
	if _, err := mailMTAStsApplyHandler(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if *reloads != 1 {
		t.Fatalf("first apply must reload once, got %d", *reloads)
	}
	return avail, enabled, params, reloads
}

func TestMTAStsApply_UnchangedDoesNotTestOrReload(t *testing.T) {
	_, _, params, reloads := mtaStsUnchangedFixture(t)
	if _, err := mailMTAStsApplyHandler(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if *reloads != 1 {
		t.Fatalf("an unchanged apply must not test or reload nginx, reloads=%d", *reloads)
	}
}

func TestMTAStsApply_ChangedVhostReloads(t *testing.T) {
	avail, _, params, reloads := mtaStsUnchangedFixture(t)
	vhost := filepath.Join(avail, "example.test-mta-sts.conf")
	if err := os.WriteFile(vhost, []byte("# stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mailMTAStsApplyHandler(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if *reloads != 2 {
		t.Fatalf("a changed vhost must reload, reloads=%d", *reloads)
	}
}

func TestMTAStsApply_EnabledPathRegularFileIsFullApply(t *testing.T) {
	_, enabled, params, reloads := mtaStsUnchangedFixture(t)
	link := filepath.Join(enabled, "example.test-mta-sts.conf")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("stray"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mailMTAStsApplyHandler(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if *reloads != 2 {
		t.Fatalf("a regular file at the enabled path is not unchanged, reloads=%d", *reloads)
	}
}

func TestMTAStsApply_EnabledLinkElsewhereIsFullApply(t *testing.T) {
	_, enabled, params, reloads := mtaStsUnchangedFixture(t)
	link := filepath.Join(enabled, "example.test-mta-sts.conf")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "other.conf"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := mailMTAStsApplyHandler(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if *reloads != 2 {
		t.Fatalf("a link pointing elsewhere is not unchanged, reloads=%d", *reloads)
	}
}
