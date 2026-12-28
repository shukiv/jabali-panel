package appseccfg

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// maxVhostFileBytes skips a config file larger than this.
const maxVhostFileBytes = 4 << 20

var serverNameLine = regexp.MustCompile(`^server_name\s+([^;#]+);`)

// ServerBlockNames reads the nginx config files and returns, for every host
// name a server_name line lists, the sorted first server_name of each server
// block that lists it. A name is usually served by one block; a name listed by
// two blocks maps to both. Lines whose first name is not a plain host name
// (the catch-all "_", wildcards, regexes) are left out, as are names that are
// not plain host names. Unreadable and oversized files are skipped.
func ServerBlockNames(files []string) map[string][]string {
	out := map[string][]string{}
	for _, f := range files {
		body, ok := readSmallFile(f)
		if !ok {
			continue
		}
		for _, fields := range serverNameLines(body) {
			primary := fields[0]
			for _, name := range fields {
				if validHostName(name) {
					out[name] = append(out[name], primary)
				}
			}
		}
	}
	for name, list := range out {
		sort.Strings(list)
		out[name] = compactStrings(list)
	}
	return out
}

// serverNameLines returns, for every uncommented server_name line of body whose
// first name is a plain host name, that line's lower-cased names in order.
func serverNameLines(body string) [][]string {
	var out [][]string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		m := serverNameLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		fields := strings.Fields(strings.ToLower(m[1]))
		if len(fields) == 0 || !validHostName(fields[0]) {
			continue
		}
		out = append(out, fields)
	}
	return out
}

// FileServerNames returns the plain host names the server_name lines of this
// one file list, lower-cased, de-duplicated, in file order. Same rules as
// ServerBlockNames. nil for an unreadable, oversized or non-regular file.
func FileServerNames(path string) []string {
	body, ok := readSmallFile(path)
	if !ok {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, fields := range serverNameLines(body) {
		for _, name := range fields {
			if validHostName(name) && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func readSmallFile(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxVhostFileBytes {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxVhostFileBytes))
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func compactStrings(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// LocalVhostNames is ServerBlockNames over this server's nginx site files: every
// file in /etc/nginx/sites-enabled (symlinks followed) and /etc/nginx/conf.d/*.conf.
// nil when sites-enabled cannot be read.
func LocalVhostNames() map[string][]string {
	const enabled = "/etc/nginx/sites-enabled"
	entries, err := os.ReadDir(enabled)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		p := filepath.Join(enabled, e.Name())
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			files = append(files, p)
		}
	}
	conf, _ := filepath.Glob("/etc/nginx/conf.d/*.conf")
	sort.Strings(files)
	return ServerBlockNames(append(files, conf...))
}

// vhostSet returns the server blocks that may serve host: the ones m records,
// else the host itself and, for a "www." host, the host without it (the
// default when nginx's config could not be read). Entries of m that are not
// plain host names are ignored.
func vhostSet(host string, m map[string][]string) []string {
	var out []string
	for _, v := range m[host] {
		if validHostName(v) {
			out = append(out, v)
		}
	}
	if len(out) > 0 {
		sort.Strings(out)
		return compactStrings(out)
	}
	out = []string{host}
	if s, ok := strings.CutPrefix(host, "www."); ok {
		out = append(out, s)
	}
	sort.Strings(out)
	return compactStrings(out)
}

// vhostUnion is the sorted union of vhostSet over hosts.
func vhostUnion(hosts []string, m map[string][]string) []string {
	var all []string
	for _, h := range hosts {
		for _, v := range vhostSet(h, m) {
			all = append(all, v)
		}
	}
	sort.Strings(all)
	return compactStrings(all)
}

// vhostSeclangLink is the chain link that requires the serving server block to
// be one of set (a non-empty list of validated names).
func vhostSeclangLink(set []string, actions string) string {
	if len(set) == 1 {
		return `SecRule REQUEST_HEADERS:` + VhostHeader + ` "@streq ` + set[0] + `" "` + actions + `"`
	}
	esc := make([]string, len(set))
	for i, s := range set {
		esc[i] = strings.ReplaceAll(s, ".", `\.`)
	}
	return `SecRule REQUEST_HEADERS:` + VhostHeader + ` "@rx ^(?:` + strings.Join(esc, "|") + `)$" "` + actions + `"`
}

// vhostExpr is the expr clause that requires the serving server block to be one of set.
func vhostExpr(set []string) string {
	return `req.Header.Get("` + VhostHeader + `") in [` + vhostList(set) + `]`
}

// vhostList is set as a comma-separated list of quoted names.
func vhostList(set []string) string {
	q := make([]string, len(set))
	for i, s := range set {
		q[i] = `"` + s + `"`
	}
	return strings.Join(q, ", ")
}
