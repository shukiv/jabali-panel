package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// nginx expands $name in a quoted fastcgi_param and has no escape for it, so a
// stored value holding one is dropped from the vhost instead of breaking it.
func TestBuildEnvParams_DropsValueWithDollar(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	got := buildEnvParams(true, []domainEnvVarParam{{Key: "APP_A", Value: "a$b"}, {Key: "APP_B", Value: "ok"}})
	want := `        fastcgi_param APP_B "ok";`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !strings.Contains(logs.String(), "APP_A") || strings.Contains(logs.String(), "a$b") {
		t.Errorf("log must name the key and never the value: %s", logs.String())
	}
}

func TestSanitisePrivacyRealm_StripsDollar(t *testing.T) {
	if got := sanitisePrivacyRealm("a$b"); got != "ab" {
		t.Fatalf("got %q, want ab", got)
	}
}

// nginxTestSeam records every command and makes `nginx -t` pass or fail.
func nginxTestSeam(t *testing.T, failTest bool) func() []string {
	t.Helper()
	origDir, origExec := nginxJabaliDir, execCommandContext
	nginxJabaliDir = t.TempDir()
	var mu sync.Mutex
	var cmds []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		cmds = append(cmds, strings.Join(append([]string{name}, args...), " "))
		mu.Unlock()
		if failTest && name == "nginx" {
			return exec.CommandContext(ctx, "sh", "-c", "echo 'nginx: [emerg] unknown \"x\" variable in /etc/nginx/sites-enabled/other.conf:3' >&2; exit 1")
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { nginxJabaliDir, execCommandContext = origDir, origExec })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), cmds...)
	}
}

func TestDomainDeleteWebTeardownDisable_TestNginxThenReload(t *testing.T) {
	const dom = "dollar-removal.example.test"
	params, _ := json.Marshal(map[string]string{"domain": dom})
	paths := map[string]func() error{
		"RemoveDomainNginxConfig": func() error { return removeDomainNginxConfig(context.Background(), dom) },
		"WebTeardown": func() error {
			_, err := domainWebTeardownHandler(context.Background(), params)
			return err
		},
		"DomainDisable": func() error {
			_, err := domainDisableHandler(context.Background(), params)
			return err
		},
	}
	for name, run := range paths {
		for _, fail := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/passing", true: "/failing"}[fail], func(t *testing.T) {
				var logs bytes.Buffer
				old := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
				t.Cleanup(func() { slog.SetDefault(old) })
				cmds := nginxTestSeam(t, fail)

				if err := run(); err != nil {
					t.Fatalf("handler result changed: %v", err)
				}
				got := strings.Join(cmds(), "\n")
				ti, ri := strings.Index(got, "nginx -t"), strings.Index(got, "systemctl reload nginx")
				if ti < 0 || ri < 0 || ti > ri {
					t.Fatalf("want nginx -t before reload, got:\n%s", got)
				}
				logged := strings.Contains(logs.String(), dom) && strings.Contains(logs.String(), "other.conf")
				if fail && !logged {
					t.Errorf("failure not logged with domain and failing file: %s", logs.String())
				}
				if !fail && strings.Contains(logs.String(), "level=ERROR") {
					t.Errorf("passing nginx -t logged an error: %s", logs.String())
				}
			})
		}
	}
}
