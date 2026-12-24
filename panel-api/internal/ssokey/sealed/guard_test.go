package sealed

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sealCallSites maps each production file that seals a value to the registry
// locations that file writes.
var sealCallSites = map[string][]string{
	"cmd/server/automation_token_cmd.go":                     {"automation_tokens.secret_enc"},
	"cmd/server/backup_destination_parity_cmd.go":            {"backup_destinations.password_enc"},
	"cmd/server/notify_mailbox.go":                           {"mailboxes.password_enc"},
	"cmd/server/postmaster_mailbox.go":                       {"mailboxes.password_enc"},
	"internal/api/admin_automation_tokens.go":                {"automation_tokens.secret_enc"},
	"internal/api/backup_destinations.go":                    {"backup_destinations.password_enc"},
	"internal/api/domain_git.go":                             {"domain_git_repos.token_enc"},
	"internal/api/domain_git_webhook.go":                     {"domain_git_webhooks.secret_enc"},
	"internal/api/settings_website_mail.go":                  {"server_settings.smarthost_password_enc"},
	"internal/api/ssl_cloudflare_token.go":                   {"server_settings.cf_api_token_enc"},
	"internal/api/user_backup_destinations.go":               {"user_backup_destinations.secret_enc", "user_backup_destinations.repo_password_enc"},
	"internal/api/user_cloudflare_token.go":                  {"user_cloudflare_tokens.token_enc"},
	"internal/mailboxops/mailboxops.go":                      {"mailboxes.password_enc"},
	"internal/notifsecret/notifsecret.go":                    {"notification_channels.config_json"},
	"internal/reconciler/sendmail_cred_reconcile.go":         {"mailboxes.password_enc"},
	"internal/repository/notification_channel_repository.go": {"notification_channels.config_json"},
	"internal/sso/adminer.go":                                {"users.pgadmin_password_enc"},
	"internal/workerops/workerops.go":                        {"background_workers.env_enc"},
	"internal/sso/sso.go":                                    {"users.mysqladmin_password_enc"},
	"internal/ssokey/sealed/registry.go":                     {"users.mysqladmin_password_enc", "users.pgadmin_password_enc", "automation_tokens.secret_enc", "backup_destinations.password_enc", "server_settings.cf_api_token_enc", "server_settings.smarthost_password_enc", "domain_git_repos.token_enc", "domain_git_webhooks.secret_enc", "user_cloudflare_tokens.token_enc", "user_backup_destinations.secret_enc", "user_backup_destinations.repo_password_enc", "mailboxes.password_enc", "notification_channels.config_json", "background_workers.env_enc"},
}

func TestGuard_SealCallsRegistered(t *testing.T) {
	root := filepath.Clean("../../..")
	registry := map[string]bool{}
	for _, entry := range Registry {
		registry[entry.Table+"."+entry.Column] = true
	}
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		calls, err := sealCalls(path)
		if err != nil {
			return err
		}
		if len(calls) == 0 {
			return nil
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		found[name] = true
		entries, ok := sealCallSites[filepath.ToSlash(name)]
		if !ok {
			t.Errorf("%s", sealGuardMessage(filepath.ToSlash(name), calls))
			return nil
		}
		for _, registered := range entries {
			if !registry[registered] {
				t.Errorf("%s maps to unknown sealed registry entry %q", name, registered)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file := range sealCallSites {
		if !found[file] {
			t.Errorf("stale sealCallSites entry %s: file has no Seal call", file)
		}
	}
}

func sealGuardMessage(file string, calls []string) string {
	if len(calls) > 0 {
		return file + ": register the sealed column in ssokey/sealed"
	}
	return ""
}

func sealCalls(path string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, err
	}
	var calls []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Seal" {
			return true
		}
		lowLevelCipher, isIdent := sel.X.(*ast.Ident)
		if !isIdent || lowLevelCipher.Name != "gcm" {
			calls = append(calls, "Seal")
		}
		return true
	})
	return calls, nil
}

func TestGuard_FakeSealCallFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fake.go")
	if err := os.WriteFile(path, []byte("package fake\nfunc f(k interface{ Seal([]byte) ([]byte,error) }) { _, _ = k.Seal(nil) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls, err := sealCalls(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) == 0 {
		t.Fatal("fixture did not detect Seal")
	}
	if _, registered := sealCallSites["fake.go"]; registered || sealGuardMessage("fake.go", calls) != "fake.go: register the sealed column in ssokey/sealed" {
		t.Fatalf("fake call did not fail with the registration message: %q", sealGuardMessage("fake.go", calls))
	}
}
