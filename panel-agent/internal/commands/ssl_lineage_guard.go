package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// perDomainLineageRefusal is the one guard every per-domain certificate verb
// calls before it writes, re-issues, revokes or deletes the lineage called
// name. certbot names a lineage by its bare name, so a tenant-chosen name can
// coincide with a lineage that serves more than that tenant (a shared
// certificate lives in wildcard.<domain>). It returns a non-empty reason when
// name must be left alone:
//   - its current certificate carries a wildcard SAN (per-domain certificates
//     never do; shared and panel wildcard certificates always do), or a
//     certbot lineage's certificate exists but cannot be read or parsed;
//   - it is the recorded panel mail lineage;
//   - it is the panel hostname or mail.<hostname>.
//
// A lineage that does not exist, or whose live certificate files are both
// absent, is never refused (a normal first issue, or a half-finished delete
// being retried). See lineageWildcardRefusal.
func perDomainLineageRefusal(root, name string) string {
	return lineageRefusal(root, name, true)
}

// panelLineageRefusal applies only the panel rules (recorded mail lineage and
// panel hostname). Shared-certificate callers use it, as a wildcard SAN is
// what they expect.
func panelLineageRefusal(root, name string) string {
	return lineageRefusal(root, name, false)
}

func lineageRefusal(root, name string, wildcardRule bool) string {
	if wildcardRule {
		if refuse, reason := lineageWildcardRefusal(root, name); refuse {
			return reason
		}
	}
	name = strings.ToLower(name)
	if readMailLineageRecord() == name {
		return "it is the panel mail certificate in use"
	}
	if host := strings.ToLower(lineageDeleteHostname()); host != "" && (name == host || name == "mail."+host) {
		return "it belongs to the panel hostname"
	}
	return ""
}

// lineageWildcardRefusal decides whether the certbot-managed lineage called
// name is off limits to per-domain verbs because of its certificate. A lineage
// with no renewal conf is a certificate its owner uploaded (ssl.install_custom
// writes plain files): that wildcard is the owner's own, so it is never
// refused and is removed with the domain. Shared and panel wildcard
// certificates are always issued by certbot, so they have a conf. For a
// lineage with a conf, the first of live/<name>/cert.pem and fullchain.pem
// that exists decides:
//   - it parses and has a "*." SAN: refused;
//   - it parses and has no "*." SAN: not refused;
//   - it exists but cannot be read or parsed: refused, as nobody can tell
//     whether it is shared (an admin can still act on it);
//   - both are absent: not refused, so a domain delete that stopped half way
//     can finish its cleanup on a retry.
func lineageWildcardRefusal(root, name string) (bool, string) {
	if _, err := os.Stat(filepath.Join(root, "renewal", name+".conf")); err != nil {
		return false, ""
	}
	for _, f := range []string{"cert.pem", "fullchain.pem"} {
		p := filepath.Join(root, "live", name, f)
		if _, err := os.Lstat(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return true, "certificate could not be read"
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return true, "certificate could not be read"
		}
		cert, err := parseLeafCert(string(data))
		if err != nil {
			return true, "certificate could not be read"
		}
		for _, n := range cert.DNSNames {
			if strings.HasPrefix(n, "*.") {
				return true, "it is a wildcard or shared certificate"
			}
		}
		return false, ""
	}
	return false, ""
}

// lineageRefusedError is the error a refused verb returns.
func lineageRefusedError(name, reason string) error {
	return &agentwire.AgentError{
		Code:    agentwire.CodeFailedPrecondition,
		Message: fmt.Sprintf("certificate %q is not managed per domain: %s", name, reason),
	}
}
