package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const staleMailVhost = "# vhost from an older agent\n"

// seedMailVhost puts an older render in place the way a previous apply would.
func seedMailVhost(t *testing.T, avail, enabl, domain string) string {
	t.Helper()
	cfg := filepath.Join(avail, domain+"-mail.conf")
	if err := os.WriteFile(cfg, []byte(staleMailVhost), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfg, filepath.Join(enabl, domain+"-mail.conf")); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func applyMailVhostWith(t *testing.T, p webmailVhostApplyParams) error {
	t.Helper()
	params, _ := json.Marshal(p)
	_, err := webmailVhostApplyHandler(context.Background(), params)
	return err
}

// An existing mail vhost is re-rendered with the template's current content.
func TestWebmailVhostApply_RewritesAnOlderRender(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)
	cfg := seedMailVhost(t, avail, enabl, "example.com")
	p := mailVhostParams("example.com")
	p.DocRoot = "/home/u/public_html/example.com"
	if err := applyMailVhostWith(t, p); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(cfg)
	if !strings.Contains(string(got), "location @acme_docroot") || cap.calls != 1 {
		t.Fatalf("older render not replaced (reloads=%d):\n%s", cap.calls, got)
	}
}

// A re-render that nginx -t refuses leaves the previous vhost in place and
// linked: the host keeps the mail vhost it had.
func TestWebmailVhostApply_FailedTestKeepsThePreviousVhost(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)
	cfg := seedMailVhost(t, avail, enabl, "example.com")
	cap.fail = errors.New("nginx -t: refused")
	stubNginxT(t, func(ctx context.Context) *exec.Cmd { return exec.CommandContext(ctx, "true") }) // the restored vhost passes
	if err := applyMailVhostWith(t, mailVhostParams("example.com")); err == nil {
		t.Fatal("a refused nginx -t must surface")
	}
	got, err := os.ReadFile(cfg)
	if err != nil || string(got) != staleMailVhost {
		t.Fatalf("previous vhost not kept: err=%v content=%q", err, got)
	}
	if _, err := os.Lstat(filepath.Join(enabl, "example.com-mail.conf")); err != nil {
		t.Fatalf("previous vhost no longer linked: %v", err)
	}
	if _, err := os.Stat(cfg + ".tmp"); err == nil {
		t.Fatal("tmp file left behind")
	}
}

// A first-time vhost that nginx refuses is still dropped.
func TestWebmailVhostApply_FailedTestDropsANewVhost(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)
	cap.fail = errors.New("nginx -t: refused")
	if err := applyMailVhostWith(t, mailVhostParams("example.com")); err == nil {
		t.Fatal("a refused nginx -t must surface")
	}
	for _, d := range []string{avail, enabl} {
		if m, _ := filepath.Glob(filepath.Join(d, "*")); len(m) != 0 {
			t.Fatalf("a refused new vhost must not stay in %s: %v", d, m)
		}
	}
}

// stubNginxT replaces the `nginx -t` the restore path runs.
func stubNginxT(t *testing.T, cmd func(ctx context.Context) *exec.Cmd) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, _ string, _ ...string) *exec.Cmd { return cmd(ctx) }
	t.Cleanup(func() { execCommandContext = prev })
}

// When the previous content is itself what nginx refuses (the test fails
// while the vhost is linked and passes without it), keeping it would wedge
// every later reload on the host: the vhost is removed.
func TestWebmailVhostApply_FailedTestRemovesAPreviousVhostThatIsTheCause(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)
	cfg := seedMailVhost(t, avail, enabl, "example.com")
	link := filepath.Join(enabl, "example.com-mail.conf")
	cap.fail = errors.New("nginx -t: refused")
	stubNginxT(t, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "test", "!", "-e", link) // passes only while unlinked
	})
	if err := applyMailVhostWith(t, mailVhostParams("example.com")); err == nil {
		t.Fatal("a refused nginx -t must surface")
	}
	for _, p := range []string{cfg, link} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s left behind though the previous vhost is the cause", p)
		}
	}
}

// When nginx -t fails with or without the vhost, the breakage is elsewhere and
// the previous vhost stays.
func TestWebmailVhostApply_FailedTestKeepsAPreviousVhostWhenNginxIsBrokenElsewhere(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)
	cfg := seedMailVhost(t, avail, enabl, "example.com")
	cap.fail = errors.New("nginx -t: refused")
	stubNginxT(t, func(ctx context.Context) *exec.Cmd { return exec.CommandContext(ctx, "false") })
	if err := applyMailVhostWith(t, mailVhostParams("example.com")); err == nil {
		t.Fatal("a refused nginx -t must surface")
	}
	if got, err := os.ReadFile(cfg); err != nil || string(got) != staleMailVhost {
		t.Fatalf("previous vhost not kept: err=%v content=%q", err, got)
	}
	if _, err := os.Lstat(filepath.Join(enabl, "example.com-mail.conf")); err != nil {
		t.Fatalf("previous vhost no longer linked: %v", err)
	}
}
