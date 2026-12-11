package commands

// wordpress_integrity.go: check a WordPress install's files against the
// official checksums without running any of the site's code (contract and
// reasoning in agentwire/wp_integrity.go). Everything is read as root through
// a filesafe scope confined to the account's home: openat2 RESOLVE_BENEATH and
// O_NOFOLLOW, so a symlink planted in the site can't point a read elsewhere.

import (
	"context"
	"crypto/md5" // #nosec G501 -- WordPress.org publishes core checksums as md5; this compares against them
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

const (
	wpIntegrityMaxFileBytes      = 64 << 20 // a bigger file is reported too_large, not hashed
	wpIntegrityMaxFiles          = 300000   // files looked at per call
	wpIntegrityMaxBytes          = 2 << 30  // bytes hashed per call; a sparse file counts at its full size
	wpIntegrityMaxCoreFindings   = 500
	wpIntegrityMaxPluginFindings = 200
	wpIntegrityMaxListed         = 2000    // entries per inventory list
	wpIntegrityHeaderBytes       = 8 << 10 // WordPress reads plugin headers from the first 8 KiB
	wpIntegrityMaxPHPPerDir      = 50      // top-level files of a plugin folder searched for its header
)

var (
	wpLocalPackageRe = regexp.MustCompile(`(?m)^\$wp_local_package\s*=\s*'([A-Za-z0-9_]{0,20})';`)
	// A localized build appends a blank line and the language line to the
	// en_US version.php; both go, and nothing else may share those lines.
	wpLocalPackageLineRe = regexp.MustCompile(`(?m)^(?:[ \t]*\r?\n)?\$wp_local_package\s*=\s*'[^'\n]*';[ \t]*(?:\r?\n|\z)`)
	wpPluginNameRe       = regexp.MustCompile(`(?mi)^[ \t/*#@]*Plugin Name:[ \t]*\S`)
	wpPHPFileRe          = regexp.MustCompile(`(?i)\.(php[0-9]?|phtml|phar|pht|phps)$`)
	wpSlugRe             = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
)

var (
	errWPTooManyFiles = fmt.Errorf("the install has more than %d files", wpIntegrityMaxFiles)
	errWPTooMuchData  = fmt.Errorf("the install has more than %d GiB of files to check", wpIntegrityMaxBytes>>30)
)

// wpBudget bounds one compare call: files looked at and bytes hashed. A
// tenant's files cost the root agent CPU, and sparse files cost no quota.
type wpBudget struct {
	files int
	bytes int64
}

func (b *wpBudget) file() error {
	if b.files--; b.files < 0 {
		return errWPTooManyFiles
	}
	return nil
}

// wpIntegrityTarget validates the install and returns its cleaned path and a
// scope confined to the owner's home.
func wpIntegrityTarget(installPath, osUser string) (string, *filesafe.Scope, error) {
	bad := func(msg string) error {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: msg}
	}
	if !usernameRegex.MatchString(osUser) {
		return "", nil, bad("os_user is not a valid account name")
	}
	if !filepath.IsAbs(installPath) || filepath.Clean(installPath) != strings.TrimSuffix(installPath, "/") {
		return "", nil, bad("install_path must be a clean absolute path")
	}
	root := filepath.Clean(installPath)
	if _, account, err := tenantHomeOf(root); err != nil || account != osUser {
		return "", nil, bad("install_path must be in os_user's home")
	}
	scope, err := tenantScope(root)
	if err != nil {
		return "", nil, bad(err.Error())
	}
	return root, scope, nil
}

// wpSafeRel accepts a manifest path only if it stays inside its base.
func wpSafeRel(p string) bool {
	return p != "" && p != "." && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "..") &&
		path.Clean(p) == p && !strings.ContainsRune(p, 0)
}

// wpRefused says a path could not be opened because a link or a non-folder is
// in the way (RESOLVE_BENEATH answers EXDEV, O_NOFOLLOW ELOOP or ENOTDIR).
func wpRefused(err error) bool {
	return errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR)
}

// wpHashFile hashes a regular file through the scope. issue is set, and sum
// empty, when the file is missing, not a regular file or too large.
func wpHashFile(scope *filesafe.Scope, p string, newHash func() hash.Hash, budget *wpBudget) (sum, issue string, err error) {
	li, err := scope.ExistsInScope(p)
	switch {
	case wpRefused(err):
		return "", agentwire.WPIssueNotRegular, nil
	case err != nil:
		return "", "", err
	case li == nil:
		return "", agentwire.WPIssueMissing, nil
	case !li.Mode.IsRegular():
		return "", agentwire.WPIssueNotRegular, nil
	case li.Size > wpIntegrityMaxFileBytes:
		return "", agentwire.WPIssueTooLarge, nil
	}
	f, err := scope.OpenInScope(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if wpRefused(err) {
		return "", agentwire.WPIssueNotRegular, nil
	}
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	// The file may have changed since the lstat: decide on the open file,
	// charge its size before reading and read no more than that.
	st, err := f.Stat()
	switch {
	case err != nil:
		return "", "", err
	case !st.Mode().IsRegular():
		return "", agentwire.WPIssueNotRegular, nil
	case st.Size() > wpIntegrityMaxFileBytes:
		return "", agentwire.WPIssueTooLarge, nil
	}
	if budget.bytes -= st.Size(); budget.bytes < 0 {
		return "", "", errWPTooMuchData
	}
	h := newHash()
	if _, err := io.Copy(h, io.LimitReader(f, st.Size())); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(h.Sum(nil)), "", nil
}

// wpHashVersionPHP is the md5 of version.php without its $wp_local_package
// line: a localized build adds that line to the en_US file.
func wpHashVersionPHP(p string) (sum, issue string, err error) {
	b, err := readTenantRegular(p)
	if os.IsNotExist(err) {
		return "", agentwire.WPIssueMissing, nil
	}
	if err != nil {
		return "", agentwire.WPIssueNotRegular, nil
	}
	s := md5.Sum(wpLocalPackageLineRe.ReplaceAll(b, nil)) // #nosec G401 -- see the import
	return hex.EncodeToString(s[:]), "", nil
}

// wpWalk calls fn for every entry under dir that is not a folder (links
// included, never followed), rel being its path from the walk's base.
func wpWalk(ctx context.Context, scope *filesafe.Scope, dir, rel string, budget *wpBudget, fn func(rel string)) error {
	entries, err := scope.ReadDirInScope(dir)
	if os.IsNotExist(err) || wpRefused(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := budget.file(); err != nil {
			return err
		}
		r := path.Join(rel, e.Name)
		if e.IsDir {
			if err := wpWalk(ctx, scope, filepath.Join(dir, e.Name), r, budget, fn); err != nil {
				return err
			}
			continue
		}
		fn(r)
	}
	return nil
}

// wpFindings collects findings up to a cap and flags the report truncated.
type wpFindings struct {
	list      []agentwire.WPIntegrityFinding
	max       int
	truncated *bool
}

func (f *wpFindings) add(p, issue string) {
	if len(f.list) >= f.max {
		*f.truncated = true
		return
	}
	f.list = append(f.list, agentwire.WPIntegrityFinding{Path: p, Issue: issue})
}

// wpSpecialHash may hash one file its own way; handled false leaves the file
// to wpHashFile.
type wpSpecialHash func(rel string) (sum, issue string, handled bool, err error)

// wpCompareFiles checks base's files against want (path -> accepted hex
// sums). It returns how many files it looked at and the set of valid paths
// in want, for the caller's search for unexpected files.
func wpCompareFiles(ctx context.Context, scope *filesafe.Scope, base string, want map[string][]string,
	newHash func() hash.Hash, found *wpFindings, budget *wpBudget, special wpSpecialHash) (int, map[string]bool, error) {
	expected := make(map[string]bool, len(want))
	paths := make([]string, 0, len(want))
	for p := range want {
		if wpSafeRel(p) {
			expected[p] = true
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	checked := 0
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return checked, expected, err
		}
		if err := budget.file(); err != nil {
			return checked, expected, err
		}
		var sum, issue string
		var err error
		handled := false
		if special != nil {
			sum, issue, handled, err = special(p)
		}
		if !handled {
			sum, issue, err = wpHashFile(scope, filepath.Join(base, filepath.FromSlash(p)), newHash, budget)
		}
		if err != nil {
			return checked, expected, fmt.Errorf("%s: %w", p, err)
		}
		checked++
		if issue != "" {
			found.add(p, issue)
			continue
		}
		ok := false
		for _, w := range want[p] {
			if strings.EqualFold(w, sum) {
				ok = true
				break
			}
		}
		if !ok {
			found.add(p, agentwire.WPIssueModified)
		}
	}
	return checked, expected, nil
}

func wpCompareCore(ctx context.Context, scope *filesafe.Scope, root string, core map[string]string, fallback bool,
	rep *agentwire.WPIntegrityReport, budget *wpBudget) error {
	want := make(map[string][]string, len(core))
	for p, sum := range core {
		if !strings.HasPrefix(p, "wp-content/") {
			want[p] = []string{sum}
		}
	}
	var special wpSpecialHash
	if fallback {
		special = func(rel string) (string, string, bool, error) {
			if rel != "wp-includes/version.php" {
				return "", "", false, nil
			}
			sum, issue, err := wpHashVersionPHP(filepath.Join(root, "wp-includes", "version.php"))
			return sum, issue, true, err
		}
	}
	found := &wpFindings{max: wpIntegrityMaxCoreFindings, truncated: &rep.Truncated}
	checked, expected, err := wpCompareFiles(ctx, scope, root, want, md5.New, found, budget, special)
	if err != nil {
		return err
	}
	rep.CoreChecked = checked
	// wp-admin and wp-includes hold nothing but the release: any other file
	// is reported (malware also hides PHP in .ico and similar files).
	for _, top := range []string{"wp-admin", "wp-includes"} {
		err := wpWalk(ctx, scope, filepath.Join(root, top), top, budget, func(rel string) {
			if !expected[rel] {
				found.add(rel, agentwire.WPIssueUnexpected)
			}
		})
		if err != nil {
			return err
		}
	}
	// The top folder also holds the site's own files: only PHP is reported,
	// and wp-config.php is the site's own.
	entries, err := scope.ReadDirInScope(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir || expected[e.Name] || e.Name == "wp-config.php" || !wpPHPFileRe.MatchString(e.Name) {
			continue
		}
		found.add(e.Name, agentwire.WPIssueUnexpected)
	}
	rep.Core = found.list
	return nil
}

func wpComparePlugin(ctx context.Context, scope *filesafe.Scope, root, slug string, want map[string][]string,
	rep *agentwire.WPIntegrityReport, budget *wpBudget) error {
	dir := filepath.Join(root, "wp-content", "plugins", slug)
	found := &wpFindings{max: wpIntegrityMaxPluginFindings, truncated: &rep.Truncated}
	checked, expected, err := wpCompareFiles(ctx, scope, dir, want, sha256.New, found, budget, nil)
	if err != nil {
		return err
	}
	// Plugins write caches and logs into their own folder: only PHP files the
	// release lacks are reported.
	err = wpWalk(ctx, scope, dir, "", budget, func(rel string) {
		if !expected[rel] && wpPHPFileRe.MatchString(rel) {
			found.add(rel, agentwire.WPIssueUnexpected)
		}
	})
	if err != nil {
		return err
	}
	rep.Plugins = append(rep.Plugins, agentwire.WPIntegrityPluginReport{Slug: slug, Checked: checked, Findings: found.list})
	return nil
}

// wpBundleManifest hashes the files a site gets from Jabali's own copy of
// the plugin (root-owned): cachePluginShipped, never its tests or scripts.
func wpBundleManifest(dir string) (map[string][]string, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, name := range cachePluginShipped {
		err := filepath.WalkDir(filepath.Join(dir, name), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && p == filepath.Join(dir, name) {
				return nil // not in this bundle; staging skips it too
			}
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s := sha256.Sum256(b)
			out[filepath.ToSlash(rel)] = []string{hex.EncodeToString(s[:])}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// wpReadHead reads the start of a regular file in the scope.
func wpReadHead(scope *filesafe.Scope, p string) []byte {
	f, err := scope.OpenInScope(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(f, wpIntegrityHeaderBytes))
	return b
}

// wpPluginVersion finds the plugin's main file (a top-level PHP file with a
// Plugin Name header, <slug>.php first) and returns its Version header.
func wpPluginVersion(scope *filesafe.Scope, dir, slug string) string {
	entries, err := scope.ReadDirInScope(dir)
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		if e.IsDir || e.IsSymlink || !strings.EqualFold(filepath.Ext(e.Name), ".php") {
			continue
		}
		if e.Name == slug+".php" {
			names = append([]string{e.Name}, names...)
		} else {
			names = append(names, e.Name)
		}
	}
	for i, n := range names {
		if i >= wpIntegrityMaxPHPPerDir {
			break
		}
		head := wpReadHead(scope, filepath.Join(dir, n))
		if !wpPluginNameRe.Match(head) {
			continue
		}
		if m := pluginHeaderVersionRe.FindSubmatch(head); m != nil {
			return string(m[1])
		}
		return ""
	}
	return ""
}

func wpIntegrityInventoryHandler(_ context.Context, raw json.RawMessage) (any, error) {
	var p agentwire.WPIntegrityInventoryParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	root, scope, err := wpIntegrityTarget(p.InstallPath, p.OSUser)
	if err != nil {
		return nil, err
	}
	b, err := readTenantRegular(filepath.Join(root, "wp-includes", "version.php"))
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
			Message: "wp-includes/version.php can't be read: is this a WordPress install?"}
	}
	m := wpVersionRe.FindSubmatch(b)
	if m == nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "wp-includes/version.php has no $wp_version"}
	}
	inv := agentwire.WPIntegrityInventory{
		Version: string(m[1]), Plugins: []agentwire.WPIntegrityPlugin{},
		MUPlugins: []string{}, DropIns: []string{}, PluginFiles: []string{}, Themes: []string{},
	}
	if lm := wpLocalPackageRe.FindSubmatch(b); lm != nil {
		inv.Locale = string(lm[1])
	}
	content := filepath.Join(root, "wp-content")
	list := func(dir string, keep func(filesafe.LeafInfo) bool, add func(filesafe.LeafInfo)) {
		entries, err := scope.ReadDirInScope(dir)
		if err != nil {
			return
		}
		n := 0
		for _, e := range entries {
			if keep(e) && n < wpIntegrityMaxListed {
				add(e)
				n++
			}
		}
	}
	isPHPFile := func(e filesafe.LeafInfo) bool { return !e.IsDir && wpPHPFileRe.MatchString(e.Name) }
	list(content, isPHPFile, func(e filesafe.LeafInfo) { inv.DropIns = append(inv.DropIns, e.Name) })
	plugins := filepath.Join(content, "plugins")
	list(plugins, func(e filesafe.LeafInfo) bool { return e.IsDir || isPHPFile(e) }, func(e filesafe.LeafInfo) {
		if !e.IsDir {
			inv.PluginFiles = append(inv.PluginFiles, e.Name)
			return
		}
		inv.Plugins = append(inv.Plugins, agentwire.WPIntegrityPlugin{
			Slug: e.Name, Version: wpPluginVersion(scope, filepath.Join(plugins, e.Name), e.Name)})
	})
	list(filepath.Join(content, "mu-plugins"), func(filesafe.LeafInfo) bool { return true },
		func(e filesafe.LeafInfo) { inv.MUPlugins = append(inv.MUPlugins, e.Name) })
	list(filepath.Join(content, "themes"), func(e filesafe.LeafInfo) bool { return e.IsDir },
		func(e filesafe.LeafInfo) { inv.Themes = append(inv.Themes, e.Name) })
	return inv, nil
}

func wpIntegrityCompareHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p agentwire.WPIntegrityCompareParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	root, scope, err := wpIntegrityTarget(p.InstallPath, p.OSUser)
	if err != nil {
		return nil, err
	}
	for slug := range p.Plugins {
		if !wpSlugRe.MatchString(slug) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("plugin slug %q is not valid", slug)}
		}
	}
	budget := wpBudget{files: wpIntegrityMaxFiles, bytes: wpIntegrityMaxBytes}
	if p.MaxBytes > 0 && p.MaxBytes < budget.bytes {
		budget.bytes = p.MaxBytes
	}
	startBytes := budget.bytes
	rep := agentwire.WPIntegrityReport{}
	fail := func(err error) (any, error) {
		if errors.Is(err, errWPTooManyFiles) || errors.Is(err, errWPTooMuchData) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: err.Error() + "; not checked"}
		}
		return nil, bkInternal("check WordPress files", err)
	}
	if p.Core != nil {
		if err := wpCompareCore(ctx, scope, root, p.Core, p.CoreLocaleFallback, &rep, &budget); err != nil {
			return fail(err)
		}
	}
	slugs := make([]string, 0, len(p.Plugins))
	for s := range p.Plugins {
		slugs = append(slugs, s)
	}
	sort.Strings(slugs)
	for _, s := range slugs {
		if err := wpComparePlugin(ctx, scope, root, s, p.Plugins[s], &rep, &budget); err != nil {
			return fail(err)
		}
	}
	for _, s := range p.Bundled {
		if s != "jabali-cache" {
			continue // the only plugin Jabali ships
		}
		want, err := wpBundleManifest(bundledCachePluginSrc)
		if err != nil {
			continue // no bundle on this host: nothing to compare with
		}
		if err := wpComparePlugin(ctx, scope, root, s, want, &rep, &budget); err != nil {
			return fail(err)
		}
	}
	rep.Hashed = startBytes - budget.bytes
	return rep, nil
}

func init() {
	Default.Register(agentwire.WPIntegrityInventoryCmd, wpIntegrityInventoryHandler)
	Default.Register(agentwire.WPIntegrityCompareCmd, wpIntegrityCompareHandler)
}
