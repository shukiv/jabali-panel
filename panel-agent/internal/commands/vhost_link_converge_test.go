package commands

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"text/template"
	"time"
)

const convergeOldServe = "    # server\n    disable_symlinks if_not_owner from=$document_root;\n    index index.php;\n"

const convergeACME = `server {
    location ^~ /.well-known/acme-challenge/ {
        default_type "text/plain";
        root %s;
        try_files $uri =404;
        auth_basic off;
    }
}
`

// convergeEnv points the converger at a temp dir and records the commands it
// runs; nginx -t fails from its failFrom-th call on (0 = never).
func convergeEnv(t *testing.T, failFrom int) (dir string, cmds func() []string, chowns func() int) {
	t.Helper()
	dir = t.TempDir()
	oldDir, oldExec, oldChown := vhostConvergeDir, execCommandContext, convergeChown
	vhostConvergeDir = dir
	var ran []string
	var nchown, nginxCalls int
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		ran = append(ran, strings.Join(append([]string{name}, args...), " "))
		if name == "nginx" {
			nginxCalls++
		}
		if failFrom > 0 && name == "nginx" && nginxCalls >= failFrom {
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "true")
	}
	convergeChown = func(p string, uid, gid int) error { nchown++; return os.Chown(p, uid, gid) }
	t.Cleanup(func() { vhostConvergeDir, execCommandContext, convergeChown = oldDir, oldExec, oldChown })
	return dir, func() []string { return ran }, func() int { return nchown }
}

func convWrite(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func convRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConvergeLinkChecks_Edits(t *testing.T) {
	withCheck := strings.Replace(strings.Replace(convergeACME, "%s", "/home/u/p", 1),
		"try_files $uri =404;\n", "try_files $uri =404;\n        disable_symlinks if_not_owner;\n", 1)
	cases := []struct{ name, in, want string }{
		{"old serve line keeps indentation and other bytes", convergeOldServe,
			"    # server\n    disable_symlinks if_not_owner;\n    index index.php;\n"},
		{"acme under /home gets the line after try_files",
			strings.Replace(convergeACME, "%s", "/home/u/domains/e.com/public_html", 1),
			strings.Replace(strings.Replace(convergeACME, "%s", "/home/u/domains/e.com/public_html", 1),
				"try_files $uri =404;\n", "try_files $uri =404;\n        disable_symlinks if_not_owner;\n", 1)},
		{"acme under /var/www untouched", strings.Replace(convergeACME, "%s", "/var/www/jabali-acme", 1),
			strings.Replace(convergeACME, "%s", "/var/www/jabali-acme", 1)},
		{"acme that already has the line untouched", withCheck, withCheck},
		{"@acme_docroot under /home gets the line",
			"  location @acme_docroot {\n    root /home/u/p;\n    try_files $uri =404;\n  }\n",
			"  location @acme_docroot {\n    root /home/u/p;\n    try_files $uri =404;\n    disable_symlinks if_not_owner;\n  }\n"},
	}
	for _, c := range cases {
		if got := convergeLinkChecks(c.in); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestConvergeVhostLinkChecks_Files(t *testing.T) {
	dir, cmds, chowns := convergeEnv(t, 0)
	old := convWrite(t, dir, "a.conf", convergeOldServe, 0o640)
	cur := convWrite(t, dir, "b.conf", "server {\n    disable_symlinks if_not_owner;\n}\n", 0o644)
	outside := t.TempDir()
	target := convWrite(t, outside, "t.conf", convergeOldServe, 0o644)
	if err := os.Symlink(target, filepath.Join(dir, "link.conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	convWrite(t, dir, "notes.txt", convergeOldServe, 0o644)

	lg := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	got := convergeVhostLinkChecks(context.Background(), lg)
	if len(got) != 1 || got[0] != "a.conf" {
		t.Fatalf("changed = %v, want [a.conf]", got)
	}
	if s := convRead(t, old); !strings.Contains(s, "disable_symlinks if_not_owner;\n") || strings.Contains(s, "from=") {
		t.Fatalf("a.conf not converged: %q", s)
	}
	if convRead(t, cur) != "server {\n    disable_symlinks if_not_owner;\n}\n" {
		t.Fatal("current file rewritten")
	}
	if convRead(t, target) != convergeOldServe {
		t.Fatal("symlink target rewritten")
	}
	if convRead(t, filepath.Join(dir, "notes.txt")) != convergeOldServe {
		t.Fatal("non-.conf file rewritten")
	}
	fi, _ := os.Stat(old)
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, want 0640", fi.Mode().Perm())
	}
	st := fi.Sys().(*syscall.Stat_t)
	if int(st.Uid) != os.Getuid() || chowns() != 1 {
		t.Fatalf("owner kept? uid=%d chowns=%d", st.Uid, chowns())
	}
	want := []string{"nginx -t", "nginx -t", "systemctl reload nginx"}
	if strings.Join(cmds(), "|") != strings.Join(want, "|") {
		t.Fatalf("cmds = %v, want %v", cmds(), want)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".converge-") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}

	// Second run: nothing to do, nothing run.
	before := len(cmds())
	if got := convergeVhostLinkChecks(context.Background(), lg); got != nil {
		t.Fatalf("second run changed %v", got)
	}
	if len(cmds()) != before {
		t.Fatalf("second run ran commands: %v", cmds()[before:])
	}
}

func TestConvergeVhostLinkChecks_SummaryLine(t *testing.T) {
	dir, _, _ := convergeEnv(t, 0)
	convWrite(t, dir, "a.conf", convergeOldServe, 0o644)
	convWrite(t, dir, "b.conf", convergeOldServe, 0o644)
	var buf bytes.Buffer
	convergeVhostLinkChecks(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)))
	if !strings.Contains(buf.String(), "vhost link-check converge: 2 vhost file(s) updated: a.conf, b.conf") {
		t.Fatalf("summary line missing: %s", buf.String())
	}
}

func TestConvergeVhostLinkChecks_NginxTestFailsRestores(t *testing.T) {
	dir, cmds, _ := convergeEnv(t, 2)
	acme := strings.Replace(convergeACME, "%s", "/home/u/p", 1)
	a := convWrite(t, dir, "a.conf", convergeOldServe, 0o640)
	b := convWrite(t, dir, "b.conf", acme, 0o644)
	got := convergeVhostLinkChecks(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if got != nil {
		t.Fatalf("reported changes after failed test: %v", got)
	}
	if convRead(t, a) != convergeOldServe || convRead(t, b) != acme {
		t.Fatal("files not restored byte-identical")
	}
	if fi, _ := os.Stat(a); fi.Mode().Perm() != 0o640 {
		t.Fatalf("restored mode = %v", fi.Mode().Perm())
	}
	for _, c := range cmds() {
		if strings.Contains(c, "reload") {
			t.Fatalf("reloaded after failed test: %v", cmds())
		}
	}
}

func TestConvergeVhostLinkChecks_CurrentRendersAreIdempotent(t *testing.T) {
	dir, cmds, _ := convergeEnv(t, 0)
	vd := canonicalCacheVhostData()
	vd.IsEnabled, vd.RedirectHTTPS = true, true
	vd.SSLCertPath, vd.SSLKeyPath = "/etc/ssl/x/fullchain.pem", "/etc/ssl/x/privkey.pem"
	dom := renderTemplateData(t, template.Must(template.New("v").Parse(vhostTemplate)), vd)
	p := mailVhostParams("example.com")
	p.DocRoot = "/home/u/public_html/example.com"
	mail := renderTemplateData(t, template.Must(template.New("m").Parse(mailVhostTemplate)), p)
	d := convWrite(t, dir, "d.conf", dom, 0o644)
	m := convWrite(t, dir, "m.conf", mail, 0o644)
	if got := convergeVhostLinkChecks(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))); got != nil {
		t.Fatalf("current render changed: %v", got)
	}
	if convRead(t, d) != dom || convRead(t, m) != mail || len(cmds()) != 0 {
		t.Fatalf("current render rewritten or commands run: %v", cmds())
	}
}

func directiveLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "disable_symlinks") {
			out = append(out, l)
		}
	}
	return out
}

func TestConvergeVhostLinkChecks_OldRenderBecomesCurrent(t *testing.T) {
	dir, _, _ := convergeEnv(t, 0)
	tmpl := template.Must(template.New("v").Parse(vhostTemplate))
	base := canonicalCacheVhostData()
	base.SSLCertPath, base.SSLKeyPath = "/etc/ssl/x/fullchain.pem", "/etc/ssl/x/privkey.pem"
	fields := templateConditionFields(tmpl)
	modes := templateModes(t, base, fields, []string{"IsEnabled", "RedirectHTTPS", "ServeHTTPS", "RootOverridden"})
	sawServe, sawACME, sawBootstrap := false, false, false
	lg := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	for name, vd := range modes {
		cur := renderTemplateData(t, tmpl, vd)
		old := cur
		if strings.Contains(old, "\n    disable_symlinks if_not_owner;\n") {
			old = strings.Replace(old, "\n    disable_symlinks if_not_owner;\n", "\n    disable_symlinks if_not_owner from=$document_root;\n", 1)
			sawServe = true
		}
		if strings.Contains(old, "try_files $uri =404;\n        disable_symlinks if_not_owner;\n") {
			old = strings.Replace(old, "try_files $uri =404;\n        disable_symlinks if_not_owner;\n", "try_files $uri =404;\n", 1)
			sawACME = true
			if vd.IsEnabled && !vd.RedirectHTTPS {
				sawBootstrap = true
			}
		}
		if old == cur {
			continue
		}
		f := convWrite(t, dir, "d.conf", old, 0o644)
		if got := convergeVhostLinkChecks(context.Background(), lg); len(got) != 1 {
			t.Fatalf("%s: changed = %v", name, got)
		}
		if a, b := directiveLines(convRead(t, f)), directiveLines(cur); strings.Join(a, "\n") != strings.Join(b, "\n") {
			t.Fatalf("%s: directives differ:\n got %q\nwant %q", name, a, b)
		}
	}
	if !sawServe || !sawACME || !sawBootstrap {
		t.Fatalf("modes missed a shape: serve=%v acme=%v bootstrap=%v", sawServe, sawACME, sawBootstrap)
	}
}

// blockNginxFrom makes the nginx -t calls from the n-th on run until their
// context is done.
func blockNginxFrom(t *testing.T, n int) {
	t.Helper()
	old, oldTO := execCommandContext, vhostConvergeExecTimeout
	vhostConvergeExecTimeout = 200 * time.Millisecond
	calls := 0
	inner := old
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "nginx" {
			calls++
			if calls >= n {
				return exec.CommandContext(ctx, "sleep", "30")
			}
		}
		return inner(ctx, name, args...)
	}
	t.Cleanup(func() { execCommandContext, vhostConvergeExecTimeout = old, oldTO })
}

// A mail vhost rendered before the per-location check existed gains it, and
// ends up with the same directive as a current render.
func TestConvergeVhostLinkChecks_OldMailRenderBecomesCurrent(t *testing.T) {
	dir, _, _ := convergeEnv(t, 0)
	p := mailVhostParams("example.com")
	p.DocRoot = "/home/u/public_html/example.com"
	cur := renderTemplateData(t, template.Must(template.New("m").Parse(mailVhostTemplate)), p)
	const check = "try_files $uri =404;\n    disable_symlinks if_not_owner;\n"
	if !strings.Contains(cur, check) {
		t.Fatal("current mail render has no @acme_docroot check")
	}
	old := strings.Replace(cur, check, "try_files $uri =404;\n", 1)
	f := convWrite(t, dir, "m.conf", old, 0o644)
	if got := convergeVhostLinkChecks(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))); len(got) != 1 {
		t.Fatalf("changed = %v", got)
	}
	if a, b := directiveLines(convRead(t, f)), directiveLines(cur); strings.Join(a, "\n") != strings.Join(b, "\n") || len(b) == 0 {
		t.Fatalf("directives differ:\n got %q\nwant %q", a, b)
	}
	if convRead(t, f) != cur {
		t.Fatal("converged file differs from the current render")
	}
}

func TestConvergeVhostLinkChecks_BaselineTimeoutChangesNothing(t *testing.T) {
	dir, cmds, _ := convergeEnv(t, 0)
	blockNginxFrom(t, 1)
	a := convWrite(t, dir, "a.conf", convergeOldServe, 0o640)
	start := time.Now()
	ConvergeVhostLinkChecks(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if time.Since(start) > 10*time.Second {
		t.Fatal("converger did not stop at its timeout")
	}
	if convRead(t, a) != convergeOldServe {
		t.Fatal("file changed although the baseline nginx -t timed out")
	}
	if len(cmds()) != 0 {
		t.Fatalf("commands after the baseline: %v", cmds())
	}
}

func TestConvergeVhostLinkChecks_SecondTestTimeoutRestores(t *testing.T) {
	dir, cmds, _ := convergeEnv(t, 0)
	blockNginxFrom(t, 2)
	a := convWrite(t, dir, "a.conf", convergeOldServe, 0o640)
	start := time.Now()
	ConvergeVhostLinkChecks(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if time.Since(start) > 10*time.Second {
		t.Fatal("converger did not stop at its timeout")
	}
	if convRead(t, a) != convergeOldServe {
		t.Fatal("file not restored after the second nginx -t timed out")
	}
	for _, c := range cmds() {
		if strings.Contains(c, "reload") {
			t.Fatalf("reloaded after a timed-out test: %v", cmds())
		}
	}
}

func TestConvergeVhostLinkChecks_BaselineFailsChangesNothing(t *testing.T) {
	dir, cmds, _ := convergeEnv(t, 1)
	a := convWrite(t, dir, "a.conf", convergeOldServe, 0o640)
	var buf bytes.Buffer
	if got := convergeVhostLinkChecks(context.Background(), slog.New(slog.NewTextHandler(&buf, nil))); got != nil {
		t.Fatalf("changed %v", got)
	}
	if convRead(t, a) != convergeOldServe {
		t.Fatal("file written despite failing baseline")
	}
	if !strings.Contains(buf.String(), "nginx -t fails before any change; link checks not applied") {
		t.Fatalf("line not logged: %s", buf.String())
	}
	if len(cmds()) != 1 {
		t.Fatalf("cmds = %v, want only the baseline nginx -t", cmds())
	}
}

func TestLogDocrootLinkOwners_OncePerProcess(t *testing.T) {
	const doc = "/home/u/domains/example.com/public_html"
	buf := fakeLinks(t, map[string]fakeLink{doc: {1000, "/home/v/site", 1001, nil}})
	logDocrootLinkOwners("example.com", doc)
	logDocrootLinkOwners("example.com", doc)
	if n := strings.Count(buf.String(), "docroot path component"); n != 1 {
		t.Fatalf("same mismatch logged %d times", n)
	}
	buf.Reset()
	pathLinkInfo = func(p string) (bool, uint32, string, uint32, error) {
		if p == doc {
			return true, 1000, "/home/w/site", 1002, nil
		}
		return false, 1000, "", 0, nil
	}
	logDocrootLinkOwners("example.com", doc)
	if n := strings.Count(buf.String(), "docroot path component"); n != 1 {
		t.Fatalf("different mismatch logged %d times", n)
	}
}
