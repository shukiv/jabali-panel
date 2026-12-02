package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestITFlowNginxDenyConfCoversTheHtaccessPaths(t *testing.T) {
	for _, tc := range []struct{ subdir, p string }{{"", ""}, {"crm", "/crm"}} {
		conf := itflowNginxDenyConf(tc.subdir)
		for _, want := range []string{
			"location = " + tc.p + "/config.php { deny all; return 404; }",
			"location ^~ " + tc.p + "/.git { deny all; return 404; }",
			"location ^~ " + tc.p + "/scripts/ { deny all; return 404; }",
			"location ^~ " + tc.p + "/cron/ { deny all; return 404; }",
			"location ^~ " + tc.p + "/libs/TCPDF/tools/ { deny all; return 404; }",
			"location ^~ " + tc.p + "/uploads/mail_unprocessed/ { deny all; return 404; }",
			"location ^~ " + tc.p + "/uploads/backups/ { deny all; return 404; }",
			"location ^~ " + tc.p + "/uploads/expenses/ { deny all; return 404; }",
			"location ^~ " + tc.p + "/uploads/ {\n    location ~* \\.(?:php|phtml|phar|phps|cgi|pl|sh)$ { deny all; return 404; }\n}",
		} {
			if !strings.Contains(conf, want) {
				t.Errorf("subdir %q: conf lacks %q:\n%s", tc.subdir, want, conf)
			}
		}
		if strings.Contains(conf, "fastcgi_pass") {
			t.Errorf("subdir %q: the deny include must not run PHP:\n%s", tc.subdir, conf)
		}
	}
}

// The deny include sits in the same per-domain dir as every other app
// snippet; its name must never be another install's.
func TestITFlowDenySnippetPathNeverCollides(t *testing.T) {
	withSnippetSeams(t)
	const dom = "shop.example.com"
	seen := map[string]string{}
	add := func(what, path string) {
		if prev, ok := seen[path]; ok {
			t.Fatalf("%s and %s share %s", prev, what, path)
		}
		seen[path] = what
	}
	add("itflow deny (docroot)", itflowDenySnippetPath(dom, ""))
	for _, sub := range []string{"root", "deny", "x", "deny-x", "x-deny", "itflow"} {
		add("itflow deny /"+sub, itflowDenySnippetPath(dom, sub))
		add("itflow rewrite /"+sub, snippetPath(dom, "itflow", sub))
	}
}

func TestWriteITFlowNginxWritesOnceAndReloadsOnlyOnChange(t *testing.T) {
	cmds := withSnippetSeams(t)
	ctx := context.Background()
	const dom = "shop.example.com"

	changed, err := writeITFlowNginx(ctx, dom, "crm")
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v", changed, err)
	}
	got, err := os.ReadFile(itflowDenySnippetPath(dom, "crm"))
	if err != nil || string(got) != itflowNginxDenyConf("crm") {
		t.Fatalf("written file = %q, %v", got, err)
	}
	if c := cmds(); len(c) != 2 || c[0] != "nginx -t" || c[1] != "systemctl reload nginx.service" {
		t.Fatalf("first write ran %q, want nginx -t then a reload", c)
	}

	changed, err = writeITFlowNginx(ctx, dom, "crm")
	if err != nil || changed {
		t.Fatalf("second write: changed=%v err=%v", changed, err)
	}
	if c := cmds(); len(c) != 2 {
		t.Fatalf("an unchanged include reloaded nginx again: %q", c)
	}

	if err := removeITFlowNginx(ctx, dom, "crm"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(itflowDenySnippetPath(dom, "crm")); !os.IsNotExist(err) {
		t.Fatalf("include still there after remove: %v", err)
	}
	if err := removeITFlowNginx(ctx, dom, "crm"); err != nil {
		t.Fatalf("removing a missing include: %v", err)
	}
}

func TestITFlowNginxHardenRefusesBadInput(t *testing.T) {
	cmds := withSnippetSeams(t)
	for _, params := range []string{
		`{"domain":"../etc","subdirectory":""}`,
		`{"domain":"shop.example.com","subdirectory":"../../x"}`,
		`{"domain":"shop.example.com","subdirectory":"a/b"}`,
		`{"domain":"","subdirectory":""}`,
	} {
		_, err := itflowNginxHardenHandler(context.Background(), json.RawMessage(params))
		var ae *agentwire.AgentError
		if !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
			t.Errorf("%s: err = %v, want invalid argument", params, err)
		}
	}
	if c := cmds(); len(c) != 0 {
		t.Fatalf("bad input reached nginx: %q", c)
	}

	out, err := itflowNginxHardenHandler(context.Background(), json.RawMessage(`{"domain":"shop.example.com","subdirectory":"/crm/"}`))
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := out.(map[string]bool); !m["changed"] {
		t.Fatalf("out = %#v, want changed", out)
	}
	if _, err := os.Stat(itflowDenySnippetPath("shop.example.com", "crm")); err != nil {
		t.Fatal(err)
	}
}
