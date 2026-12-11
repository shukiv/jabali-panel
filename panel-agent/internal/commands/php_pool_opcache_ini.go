package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/phpinidirectives"
)

// OPcache sizing per pool (GH #2466). The FPM master reads these directives
// only at startup, so a pool's override for one goes into its own scan dir,
// /etc/php/<ver>/jabali-ext/<slug>, which fpm-exec adds after the FPM conf.d.
// The directives and the pattern each value must match live in
// internal/phpinidirectives (OpcacheStartup), shared with panel-api.
// opcache.file_cache is on/off: on renders the slug's own folder under
// opcacheFileCacheRoot, never a path from the panel.
var opcacheStartupDirectives = phpinidirectives.OpcacheStartup

const opcacheFileCacheDirective = phpinidirectives.OpcacheFileCache

// opcacheFileCacheRoot holds one folder per slug for opcache.file_cache. It is
// root-owned; fpm-pre-start empties and recreates the slug's folder, owned by
// the pool's user, on every master start. A var so tests can point it at a
// temp dir.
var opcacheFileCacheRoot = "/var/cache/jabali/opcache"

const phpPoolOpcacheIniName = "30-jabali-opcache.ini"

func phpPoolOpcacheIniPath(version, slug string) string {
	return filepath.Join(phpEtcRoot, version, "jabali-ext", slug, phpPoolOpcacheIniName)
}

// splitOpcacheStartupValues separates the startup-only OPcache directives from
// the admin values the pool conf renders. It does not modify values.
func splitOpcacheStartupValues(values []KV) (pool, startup []KV) {
	for _, kv := range values {
		if _, ok := opcacheStartupDirectives[kv.Name]; ok {
			startup = append(startup, kv)
		} else {
			pool = append(pool, kv)
		}
	}
	return pool, startup
}

// applyPoolOpcacheIni writes the slug's OPcache startup ini for version, or
// removes it when there is nothing to set, and removes a copy left in another
// version's scan dir. Call it before the pool's restart. It returns whether
// anything changed: only a full restart of the master applies a change.
func applyPoolOpcacheIni(version, slug string, startup []KV) (bool, error) {
	changed := false
	others, _ := filepath.Glob(filepath.Join(phpEtcRoot, "*", "jabali-ext", slug, phpPoolOpcacheIniName))
	for _, p := range others {
		if p == phpPoolOpcacheIniPath(version, slug) {
			continue
		}
		if ok, err := removePHPDefenseFile(p); err != nil {
			return changed, fmt.Errorf("remove stale OPcache ini: %w", err)
		} else if ok {
			changed = true
		}
	}

	// opcache.file_cache is on/off, never rendered as such: on becomes the
	// slug's folder, off renders nothing.
	fileCache := false
	lines := make([]string, 0, len(startup)+3)
	for _, kv := range startup {
		if kv.Name == opcacheFileCacheDirective {
			fileCache = kv.Value == "on"
			continue
		}
		lines = append(lines, kv.Name+"="+kv.Value)
	}
	if fileCache {
		if !phpPoolSlugRegex.MatchString(slug) || strings.Contains(slug, "..") {
			return changed, fmt.Errorf("invalid pool slug %q", slug)
		}
		// PHP doesn't fill the file cache while JIT is on, and the last
		// assignment in a file wins, so these two stay the last lines.
		lines = append(lines,
			opcacheFileCacheDirective+"="+filepath.Join(opcacheFileCacheRoot, slug),
			"opcache.file_cache_consistency_checks=1",
			"opcache.jit=disable")
	}

	path := phpPoolOpcacheIniPath(version, slug)
	if len(lines) == 0 {
		ok, err := removePHPDefenseFile(path)
		if err != nil {
			return changed, fmt.Errorf("remove pool OPcache ini: %w", err)
		}
		return changed || ok, nil
	}

	var b strings.Builder
	b.WriteString("; Jabali: this pool's OPcache sizing. The master reads it at startup,\n")
	b.WriteString("; after the server-wide 15-jabali-opcache.ini (GH #2466).\n")
	b.WriteString("; RENDERED by the agent, do not edit.\n")
	for _, line := range lines {
		b.WriteString(line + "\n")
	}
	wrote, err := writePHPDefenseFile(path, []byte(b.String()))
	if err != nil {
		return changed, fmt.Errorf("write pool OPcache ini: %w", err)
	}
	return changed || wrote, nil
}

// removePoolOpcacheIni deletes a slug's OPcache startup ini in every version,
// and its OPcache file cache folder. Best-effort, for pool removal and the
// orphan reaper.
func removePoolOpcacheIni(slug string) {
	if !phpPoolSlugRegex.MatchString(slug) || strings.Contains(slug, "..") {
		return
	}
	inis, _ := filepath.Glob(filepath.Join(phpEtcRoot, "*", "jabali-ext", slug, phpPoolOpcacheIniName))
	for _, p := range inis {
		_ = os.Remove(p)
	}
	// The folder is the account's: move it aside in the root-owned parent
	// first, then delete it. Rename and RemoveAll act on a symlink itself,
	// never its target.
	dir := filepath.Join(opcacheFileCacheRoot, slug)
	if _, err := os.Lstat(dir); err != nil {
		return
	}
	trash := filepath.Join(opcacheFileCacheRoot, fmt.Sprintf(".trash-%s-%d", slug, time.Now().UnixNano()))
	if err := os.Rename(dir, trash); err != nil {
		return
	}
	_ = os.RemoveAll(trash)
}
