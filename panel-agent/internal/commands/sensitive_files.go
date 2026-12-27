package commands

import (
	"os"
	"path/filepath"
	"sort"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

// sensitiveBasenames hold tenant secrets (DB credentials, app keys, cache
// passwords) that another tenant must NOT be able to read across the shared
// www-data group via an un-sandboxed cron-php (Gitea #430 interim). They get
// 0600 owner-only: FPM and the owner's own wp-cli read them AS the owner; nginx
// never reads .php; another tenant's process (uid mismatch, no group/other bit)
// gets EACCES. The structural fix is per-user groups — see
// plans/m430-tenant-isolation-acl.md.
var sensitiveBasenames = map[string]bool{
	"wp-config.php": true,
	".env":          true,
}

// sensitiveFileMode returns 0600 for a secret-bearing file, else def. Callers
// stamping file modes (files.write, files.ingest) route through this so a
// wp-config.php / .env written or replaced via the file manager stays owner-only
// instead of the default 0640/0644 group-readable.
func sensitiveFileMode(pathOrName string, def os.FileMode) os.FileMode {
	if sensitiveBasenames[filepath.Base(pathOrName)] {
		return 0o600
	}
	return def
}

// sensitiveNames lists sensitiveBasenames in a stable order.
func sensitiveNames() []string {
	names := make([]string, 0, len(sensitiveBasenames))
	for n := range sensitiveBasenames {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// chmodFilesFindArgs returns find(1) arguments that chmod every regular file
// under root to mode, except the secret files (sensitiveBasenames, at any
// depth), which get 0600 instead. Tree-wide chmod passes use it so they never
// widen a secret file.
func chmodFilesFindArgs(root, mode string) []string {
	args := []string{root, "-type", "f", "("}
	for i, n := range sensitiveNames() {
		if i > 0 {
			args = append(args, "-o")
		}
		args = append(args, "-name", n)
	}
	return append(args, ")", "-exec", "chmod", "0600", "{}", "+",
		"-o", "-type", "f", "-exec", "chmod", mode, "{}", "+")
}

// hardenSensitiveFilesInScope re-tightens the wp-config.php / .env of the
// docroot, and of each install subfolder in subdirs ("/shop", from the panel's
// install rows), to 0600 via the escape-proof filesafe primitive: every path
// resolves beneath the account's home (the docroot outside a home), so a
// symlink out of it is refused and nothing is redirected out of the tree, and
// an unsafe subfolder name is skipped.
// Self-healing: called per reconcile from domain.create so it backfills
// pre-existing installs and re-tightens any file the file manager re-widened.
// Best-effort — never fails the caller.
func hardenSensitiveFilesInScope(username, docRoot string, subdirs ...string) {
	if username == "" || docRoot == "" {
		return
	}
	clean := filepath.Clean(docRoot)
	// Resolve from the tenant's home when the docroot is in one, so no link
	// above the docroot is followed either.
	scope, err := tenantScope(clean)
	if err != nil {
		scope, err = filesafe.NewScope("", username, []string{clean})
	}
	if err != nil {
		return
	}
	dirs := []string{clean}
	for _, s := range subdirs {
		if sub, ok := sanitizeWPSubdir(s); ok {
			dirs = append(dirs, clean+sub)
		}
	}
	for _, dir := range dirs {
		for name := range sensitiveBasenames {
			p := filepath.Join(dir, name)
			if li, serr := scope.StatInScope(p); serr == nil && li.Mode.IsRegular() {
				_ = scope.ChmodInScope(p, 0o600)
			}
		}
	}
}
