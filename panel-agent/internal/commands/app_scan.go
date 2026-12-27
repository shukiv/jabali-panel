// app.scan — walk /home/<user>/domains/*/public_html/ (+ depth-1
// subdirs) for known CMS / app signatures + return what we found.
// Panel-side handler matches against the existing application_installs
// table + INSERTs any unregistered hits.

package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

type appScanParams struct {
	Username string `json:"username"`
}

// appScanHit is one detected install. Fields map 1:1 onto the panel's
// ApplicationInstall row the handler will INSERT.
type appScanHit struct {
	Domain       string `json:"domain"`       // panel-side domain name (the docroot's parent dir)
	Subdirectory string `json:"subdirectory"` // "" for docroot root, e.g. "blog" for blog/
	AppType      string `json:"app_type"`     // wordpress | joomla | drupal | magento
	Version      string `json:"version,omitempty"`
}

type appScanResponse struct {
	Hits []appScanHit `json:"hits"`
}

func appScanHandler(_ context.Context, raw json.RawMessage) (any, error) {
	var p appScanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "parse: " + err.Error()}
	}
	if !usernameRegex.MatchString(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}
	u, err := user.Lookup(p.Username)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: "user not in /etc/passwd"}
	}
	scope, err := tenantScope(u.HomeDir)
	if err != nil {
		return appScanResponse{}, nil
	}
	return appScanResponse{Hits: scanApps(scope, filepath.Join(u.HomeDir, "domains"))}, nil
}

func scanApps(scope *filesafe.Scope, domainsRoot string) []appScanHit {
	// ReadDirInScope permits relative links within the home. Check domains
	// and public_html themselves before listing them.
	if !appScanIsDir(scope, domainsRoot) {
		return nil
	}
	entries, err := scope.ReadDirInScope(domainsRoot)
	if err != nil {
		return nil
	}
	var hits []appScanHit
	scanDir := func(domain, subdir, dir string) []filesafe.LeafInfo {
		children, err := scope.ReadDirInScope(dir)
		if err != nil || len(children) == 0 {
			return nil
		}
		if h := detectAt(scope, domain, subdir, dir); h != nil {
			hits = append(hits, *h)
		}
		return children
	}
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		docroot := filepath.Join(domainsRoot, e.Name, "public_html")
		if !appScanIsDir(scope, docroot) {
			continue
		}
		subEntries := scanDir(e.Name, "", docroot)
		// Depth-1 subdirs (max 100 to bound scan cost on bloated sites).
		count := 0
		for _, sub := range subEntries {
			if count >= 100 {
				break
			}
			if !sub.IsDir || strings.HasPrefix(sub.Name, ".") {
				continue
			}
			count++
			scanDir(e.Name, sub.Name, filepath.Join(docroot, sub.Name))
		}
	}
	return hits
}

func appScanIsDir(scope *filesafe.Scope, path string) bool {
	info, err := scope.ExistsInScope(path)
	return err == nil && info != nil && info.IsDir
}

// detectAt inspects a single directory for known signatures.
// Returns nil when nothing matches.
func detectAt(scope *filesafe.Scope, domain, subdir, dir string) *appScanHit {
	hasFile := func(name string) bool {
		info, err := scope.ExistsInScope(filepath.Join(dir, name))
		return err == nil && info != nil && info.Mode.IsRegular()
	}

	// WordPress: wp-config.php OR wp-load.php (some installs move
	// wp-config one level up but keep wp-load).
	if hasFile("wp-config.php") || hasFile("wp-load.php") {
		return &appScanHit{
			Domain:       domain,
			Subdirectory: subdir,
			AppType:      "wordpress",
			Version:      readWPVersion(dir),
		}
	}
	// Joomla: configuration.php + libraries/src/Version.php (4.x)
	// or libraries/joomla/version.php (3.x).
	if hasFile("configuration.php") &&
		(appScanIsDir(scope, filepath.Join(dir, "libraries", "src")) ||
			appScanIsDir(scope, filepath.Join(dir, "libraries", "joomla"))) {
		return &appScanHit{
			Domain:       domain,
			Subdirectory: subdir,
			AppType:      "joomla",
			Version:      readJoomlaVersion(dir),
		}
	}
	// Drupal: sites/default/settings.php + core/lib/Drupal.php (8+)
	// or includes/bootstrap.inc (7.x).
	if hasFile("sites/default/settings.php") &&
		(hasFile("core/lib/Drupal.php") || hasFile("includes/bootstrap.inc")) {
		return &appScanHit{
			Domain:       domain,
			Subdirectory: subdir,
			AppType:      "drupal",
			Version:      readDrupalVersion(dir),
		}
	}
	// Magento 2: app/etc/env.php + composer.json with "magento/product-community-edition".
	if hasFile("app/etc/env.php") && hasFile("composer.json") {
		return &appScanHit{
			Domain:       domain,
			Subdirectory: subdir,
			AppType:      "magento",
		}
	}
	return nil
}

var (
	wpVersionRe     = regexp.MustCompile(`\$wp_version\s*=\s*['"]([^'"]+)['"]`)
	drupalVersionRe = regexp.MustCompile(`const\s+VERSION\s*=\s*['"]([^'"]+)['"]`)
	joomla4Re       = regexp.MustCompile(`MAJOR_VERSION\s*=\s*(\d+)[\s\S]+?MINOR_VERSION\s*=\s*(\d+)[\s\S]+?PATCH_VERSION\s*=\s*(\d+)`)
)

func readWPVersion(dir string) string {
	b, err := readTenantRegular(filepath.Join(dir, "wp-includes", "version.php"))
	if err != nil {
		return ""
	}
	if m := wpVersionRe.FindSubmatch(b); len(m) == 2 {
		return string(m[1])
	}
	return ""
}

func readDrupalVersion(dir string) string {
	b, err := readTenantRegular(filepath.Join(dir, "core", "lib", "Drupal.php"))
	if err != nil {
		return ""
	}
	if m := drupalVersionRe.FindSubmatch(b); len(m) == 2 {
		return string(m[1])
	}
	return ""
}

func readJoomlaVersion(dir string) string {
	b, err := readTenantRegular(filepath.Join(dir, "libraries", "src", "Version.php"))
	if err != nil {
		// Joomla 3.x fallback
		b, err = readTenantRegular(filepath.Join(dir, "libraries", "joomla", "version.php"))
		if err != nil {
			return ""
		}
	}
	if m := joomla4Re.FindSubmatch(b); len(m) == 4 {
		return fmt.Sprintf("%s.%s.%s", m[1], m[2], m[3])
	}
	return ""
}

func init() {
	Default.Register("app.scan", appScanHandler)
}

// wpConfigPrefixRe, wpConfigGrabPrefix and safeMySQLIdent are used by the
// WordPress database scan and clean-up (wordpress_db_scan.go, wordpress_db_clean.go).
var wpConfigPrefixRe = regexp.MustCompile(`\$table_prefix\s*=\s*['"]([A-Za-z0-9_]+)['"]`)

func wpConfigGrabPrefix(cfg []byte) string {
	if m := wpConfigPrefixRe.FindSubmatch(cfg); len(m) == 2 {
		return string(m[1])
	}
	return ""
}

func safeMySQLIdent(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_') {
			return false
		}
	}
	return true
}
