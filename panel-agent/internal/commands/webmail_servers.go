package commands

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// webmail_servers.go — the JMAP_SERVERS line of bulwark-branding.env, the mail
// servers Bulwark trusts.
//
// Webmail on mail.<domain> signs in to https://mail.<domain>. Bulwark doesn't
// know that name, so it only contacts it when it resolves to a public address,
// and from behind NAT the server may not reach its own public address at all.
// On a server without a public IPv4 address, each domain's mail host is
// therefore listed with an internalUrl, where Bulwark's own requests go; the
// browser never sees that address.
//
// The list names every domain with webmail, and Bulwark's /api/config shows
// all of it to a host that is not bound to one server. So it is written only
// while webmailTenantServersAllowed finds nothing that could show it.
//
// Those checks are not in panel-api's fingerprint of the branding it sends.
// After an update or an interface change the domains' entries wait for the
// next send, at most the hourly audit; until then webmail behaves as it does
// without them, and nothing is shown. An administrator who turns on
// no-third-party mode or saves domainBranding in Bulwark's own admin pages
// does show the list until the next send; only an administrator can.

// webmailEnvMu is held from reading JMAP_SERVER_URL in bulwark.env through
// writing the files that carry it, so a branding call can't put the old mail
// hostname back after webmail.jmap_url.apply changed it.
var webmailEnvMu sync.Mutex

var (
	// webmailServerIDsKeyFile keys the ids of the domains' entries.
	webmailServerIDsKeyFile = "/etc/jabali-panel/bulwark-server-ids.key"
	webmailInterfaceAddrs   = net.InterfaceAddrs
)

const (
	// webmailInternalURL is Stalwart's loopback HTTP listener.
	webmailInternalURL = "http://127.0.0.1:8446"
	// apiConfigBoundMarker is in every mail vhost whose /api/config names a
	// bound host (mailVhostTemplate).
	apiConfigBoundMarker   = "# jabali: api-config-bound v1"
	webmailServerIDsKeyLen = 32
	webmailAdminConfigMax  = 4 << 20
)

// bulwarkJMAPServer is one JMAP_SERVERS entry, in Bulwark's names.
type bulwarkJMAPServer struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	URL         string `json:"url"`
	InternalURL string `json:"internalUrl"`
}

// webmailJMAPServersLine is the JMAP_SERVERS line for bulwark-branding.env:
// this server alone, as bulwark.env has it, or with mailHosts where that is
// needed and safe. It is "" when bulwark.env names no usable JMAP_SERVER_URL;
// bulwark.env's own line then applies. Called with webmailEnvMu held.
func webmailJMAPServersLine(mailHosts []string) string {
	urls, err := envFileValues(webmailJMAPEnvFile, strings.TrimSuffix(jmapServerURLKey, "="))
	if err == nil && len(urls) == 0 {
		err = errors.New("JMAP_SERVER_URL is not set")
	}
	var host string
	if err == nil {
		host, err = normalizeVhostServerName("JMAP_SERVER_URL", strings.TrimPrefix(urls[len(urls)-1], "https://"))
	}
	if err != nil {
		slog.Warn("webmail servers: left to bulwark.env", "err", err)
		return ""
	}
	alone := jmapServersLine(host)
	if err := webmailTenantServersAllowed(); err != nil {
		slog.Info("webmail servers: domains' mail hosts are not listed", "reason", err)
		return alone
	}
	line, err := tenantJMAPServersLine(host, mailHosts)
	if err != nil {
		slog.Warn("webmail servers: domains' mail hosts are not listed", "err", err)
		return alone
	}
	return line
}

func tenantJMAPServersLine(host string, mailHosts []string) (string, error) {
	key, err := webmailServerIDsKey()
	if err != nil {
		return "", err
	}
	servers := []bulwarkJMAPServer{{ID: "jabali", Label: "Mail", URL: "https://" + host, InternalURL: webmailInternalURL}}
	for _, h := range mailHosts {
		if h == host {
			continue // the entry above
		}
		servers = append(servers, bulwarkJMAPServer{ID: webmailServerID(key, h), Label: "Mail", URL: "https://" + h, InternalURL: webmailInternalURL})
	}
	js, err := json.Marshal(servers)
	if err != nil {
		return "", fmt.Errorf("encode JMAP_SERVERS: %w", err)
	}
	line := jmapServersKey + systemdEnvQuote(string(js))
	// The kernel's limit on one environment string, as for DOMAIN_BRANDING.
	if len(line) > agentwire.WebmailBrandingEnvBudget {
		return "", fmt.Errorf("JMAP_SERVERS is %d bytes, over the budget of %d bytes", len(line), agentwire.WebmailBrandingEnvBudget)
	}
	return line, nil
}

// webmailTenantServersAllowed returns why the domains' mail hosts must not be
// listed, or nil when they are needed and no page or answer shows them. What
// can't be read counts as a reason.
func webmailTenantServersAllowed() error {
	for _, check := range []func() error{checkNoPublicIPv4, checkVhostsBindAPIConfig, checkWebmailAdminConfig, checkWebmailEnvThirdParty} {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func checkNoPublicIPv4() error {
	addrs, err := webmailInterfaceAddrs()
	if err != nil {
		return fmt.Errorf("list interface addresses: %w", err)
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, _ := netip.AddrFromSlice(ipn.IP)
		if ip = ip.Unmap(); ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnatPrefix.Contains(ip) {
			return errors.New("the server has a public IPv4 address, where webmail reaches them without")
		}
	}
	return nil
}

var (
	nginxCommentLineRe    = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	bulwarkUpstreamDeclRe = regexp.MustCompile(`(?m)^[ \t]*upstream[ \t]+jabali_bulwark\b`)
)

// checkVhostsBindAPIConfig: every enabled site that uses the jabali_bulwark
// upstream names a bound host to /api/config. One rendered before that
// existed would show the whole list.
func checkVhostsBindAPIConfig() error {
	entries, err := os.ReadDir(mailVhostSitesEnabled)
	if err != nil {
		return fmt.Errorf("list enabled sites: %w", err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(mailVhostSitesEnabled, e.Name()))
		if err != nil {
			return fmt.Errorf("read enabled site: %w", err)
		}
		conf := bulwarkUpstreamDeclRe.ReplaceAllString(nginxCommentLineRe.ReplaceAllString(string(b), ""), "")
		if strings.Contains(conf, "jabali_bulwark") && !strings.Contains(string(b), apiConfigBoundMarker) {
			return fmt.Errorf("the enabled site %s doesn't bind webmail's settings request yet", e.Name())
		}
	}
	return nil
}

// checkWebmailAdminConfig: what Bulwark's own admin pages save overrides its
// environment, so saved branding would drop the wildcard that binds
// /api/config, and a saved server list would replace this one. In
// no-third-party mode every page names each server in its CSP header.
func checkWebmailAdminConfig() error {
	dirs, err := envFileValues(webmailJMAPEnvFile, "ADMIN_CONFIG_DIR")
	if err != nil {
		return err
	}
	if len(dirs) == 0 || !filepath.IsAbs(dirs[len(dirs)-1]) {
		return errors.New("bulwark.env names no ADMIN_CONFIG_DIR")
	}
	// The directory is webmail's own: nothing but a regular file is read, and
	// opening a FIFO doesn't wait.
	f, err := os.OpenFile(filepath.Join(dirs[len(dirs)-1], "config.json"), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open webmail's admin config: %w", err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return errors.New("webmail's admin config is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, webmailAdminConfigMax+1))
	if err != nil {
		return fmt.Errorf("read webmail's admin config: %w", err)
	}
	var cfg map[string]json.RawMessage
	if len(b) > webmailAdminConfigMax || json.Unmarshal(b, &cfg) != nil || cfg == nil {
		return errors.New("webmail's admin config is not a JSON object")
	}
	for _, key := range []string{"domainBranding", "jmapServers"} {
		if _, ok := cfg[key]; ok {
			return fmt.Errorf("webmail's admin config sets %s", key)
		}
	}
	if raw, ok := cfg["noThirdPartyTraffic"]; ok {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			v = string(raw) // true, false or a number
		}
		if !webmailFlagOff(v) {
			return errors.New("webmail's admin config turns on no-third-party mode")
		}
	}
	return nil
}

// checkWebmailEnvThirdParty: NO_THIRD_PARTY_TRAFFIC is off in every
// environment file jabali-webmail.service loads.
func checkWebmailEnvThirdParty() error {
	for _, path := range []string{webmailJMAPEnvFile, webmailBrandingEnvFile, webmailEditorEnvFile} {
		values, err := envFileValues(path, "NO_THIRD_PARTY_TRAFFIC")
		if err != nil {
			return err
		}
		if slices.ContainsFunc(values, func(v string) bool { return !webmailFlagOff(v) }) {
			return fmt.Errorf("%s turns on no-third-party mode", filepath.Base(path))
		}
	}
	return nil
}

// webmailFlagOff reads a NO_THIRD_PARTY_TRAFFIC value as Bulwark does: a word
// it doesn't know counts as on.
func webmailFlagOff(v string) bool {
	return slices.Contains([]string{"", "false", "0", "no", "off"}, strings.ToLower(strings.TrimSpace(v)))
}

// envFileValues returns every value key is given in the environment file
// path, in order (systemd keeps the last), without the quotes around it. A
// missing file has none.
func envFileValues(path, key string) ([]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		v = strings.TrimSpace(v)
		if n := len(v); n >= 2 && v[0] == v[n-1] && (v[0] == '"' || v[0] == '\'') {
			v = v[1 : n-1]
		}
		out = append(out, v)
	}
	return out, nil
}

// webmailServerID is the id of host's JMAP_SERVERS entry. Bulwark takes an id
// from a request without a sign-in (/api/auth/oauth/metadata), so it must not
// tell, or be guessable from, a domain name.
func webmailServerID(key []byte, host string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(host))
	return "d" + hex.EncodeToString(mac.Sum(nil))[:20]
}

// webmailServerIDsKey reads the key of webmailServerID, creating it the first
// time. It is never replaced: a file of another length is an error.
func webmailServerIDsKey() ([]byte, error) {
	key, err := os.ReadFile(webmailServerIDsKeyFile)
	if errors.Is(err, os.ErrNotExist) {
		return createWebmailServerIDsKey()
	}
	if err != nil {
		return nil, fmt.Errorf("read the server id key: %w", err)
	}
	if len(key) != webmailServerIDsKeyLen {
		return nil, fmt.Errorf("the server id key %s is %d bytes, want %d", webmailServerIDsKeyFile, len(key), webmailServerIDsKeyLen)
	}
	return key, nil
}

func createWebmailServerIDsKey() ([]byte, error) {
	key := make([]byte, webmailServerIDsKeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate the server id key: %w", err)
	}
	f, err := os.OpenFile(webmailServerIDsKeyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create the server id key: %w", err)
	}
	_, err = f.Write(key)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(webmailServerIDsKeyFile)
		return nil, fmt.Errorf("write the server id key: %w", err)
	}
	return key, nil
}
