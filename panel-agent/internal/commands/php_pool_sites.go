package commands

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

// poolSite is one domain bound to a pool (GH #2680). It gets its own pool
// section and its own socket inside the account's run dir.
type poolSite struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MaxChildren uint32 `json:"max_children"`
	// Dedicated: the domain has its own master (GH #2680). Its section stays only
	// while its vhost still passes PHP to it. Older agents ignore the flag.
	Dedicated bool `json:"dedicated,omitempty"`
}

// maxUnixSocketPath is the sun_path limit (108 bytes, NUL included) on Linux.
const maxUnixSocketPath = 108

// siteSocketRE matches a per-site socket file name as siteSocketPath writes it.
var siteSocketRE = regexp.MustCompile(`^s-[0-9a-hjkmnp-tv-z]{26}\.sock$`)

// siteSocketPath is the per-site socket: next to the account socket, named by
// the lower-case site ID. The ID is validated by the caller.
func siteSocketPath(accountSocket, siteID string) string {
	return filepath.Join(filepath.Dir(accountSocket), "s-"+strings.ToLower(siteID)+".sock")
}

// renderPoolSections renders the account's pool section and one section per
// site. Each site section is the same template with only the name, socket and
// pm sizing changed, so its open_basedir, disable_functions and admin values
// match the account's. With sites, the account section is ondemand too: a
// static or dynamic pool would hold process.max slots the sites need (GH #2680).
// It returns the socket paths of the site sections it rendered.
func renderPoolSections(tmpl *template.Template, account phpPoolSpecTemplate, sites []poolSite) (string, []string, error) {
	conf, kept, _, err := renderPoolSectionsEx(tmpl, account, sites)
	return conf, kept, err
}

// renderPoolSectionsEx is renderPoolSections plus added: the sum of the caps of
// the dedicated sites whose sections it kept. The account master's process.max
// is the sent budget plus added (GH #2680 decision 2), so the account shrinks
// only once a dedicated vhost has flipped to its own master.
func renderPoolSectionsEx(tmpl *template.Template, account phpPoolSpecTemplate, sites []poolSite) (string, []string, uint32, error) {
	var sb strings.Builder
	var added uint32
	if len(sites) == 0 {
		err := tmpl.Execute(&sb, account)
		return sb.String(), nil, 0, err
	}

	account.PmMode = "ondemand"
	if err := tmpl.Execute(&sb, account); err != nil {
		return "", nil, 0, err
	}

	used := map[string]bool{strings.ToLower(account.PoolName): true}
	seen := map[string]bool{}
	var kept []string
	for _, s := range sites {
		id := strings.ToLower(s.ID)
		sock := siteSocketPath(account.SocketPath, s.ID)
		// A socket path this long cannot bind; the site stays on the account pool.
		if seen[id] || len(sock) >= maxUnixSocketPath {
			continue
		}
		seen[id] = true
		if s.Dedicated && vhostPoolSocket(s.Name) != sock {
			continue // the vhost moved to the dedicated master; the section goes
		}

		name := "s-" + id
		if dn := strings.ToLower(s.Name); domainRegex.MatchString(dn) && !used[dn] {
			name = dn
		}
		used[name] = true

		site := account
		site.PoolName = name
		site.SocketPath = sock
		site.PmMode = "ondemand"
		site.PmMaxChildren = s.MaxChildren
		sb.WriteString("\n")
		if err := tmpl.Execute(&sb, site); err != nil {
			return "", nil, 0, err
		}
		kept = append(kept, sock)
		if s.Dedicated {
			added += s.MaxChildren
		}
	}
	return sb.String(), kept, added, nil
}

// pruneSiteSockets removes per-site socket files in dir that are not in keep
// (full socket paths). Best effort: a leftover socket is only a stale file, and
// the next apply tries again.
func pruneSiteSockets(dir string, keep []string) {
	keepNames := map[string]bool{}
	for _, k := range keep {
		keepNames[filepath.Base(k)] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("php pool: list site sockets", "dir", dir, "err", err)
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !siteSocketRE.MatchString(name) || keepNames[name] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			slog.Warn("php pool: remove stale site socket", "file", name, "err", err)
		}
	}
}
