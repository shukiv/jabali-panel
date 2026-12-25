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
//     never do; shared and panel wildcard certificates always do);
//   - it is the recorded panel mail lineage;
//   - it is the panel hostname or mail.<hostname>.
//
// A lineage that does not exist is never refused (a normal first issue). A
// certificate that cannot be read or parsed is not a reason by itself: old
// broken lineages must stay cleanable.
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
	if wildcardRule && lineageHasWildcardSAN(root, name) {
		return "it is a wildcard or shared certificate"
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

// lineageHasWildcardSAN reports whether the certbot-managed lineage's current
// certificate has a "*." SAN. Unreadable or unparsable certificates report
// false. A lineage with no renewal conf is a certificate its owner uploaded
// (ssl.install_custom writes plain files): that wildcard is the owner's own,
// so it stays replaceable and is removed with the domain. Shared and panel
// wildcard certificates are always issued by certbot, so they have a conf.
func lineageHasWildcardSAN(root, name string) bool {
	if _, err := os.Stat(filepath.Join(root, "renewal", name+".conf")); err != nil {
		return false
	}
	for _, f := range []string{"cert.pem", "fullchain.pem"} {
		data, err := os.ReadFile(filepath.Join(root, "live", name, f))
		if err != nil {
			continue
		}
		cert, err := parseLeafCert(string(data))
		if err != nil {
			return false
		}
		for _, n := range cert.DNSNames {
			if strings.HasPrefix(n, "*.") {
				return true
			}
		}
		return false
	}
	return false
}

// lineageRefusedError is the error a refused verb returns.
func lineageRefusedError(name, reason string) error {
	return &agentwire.AgentError{
		Code:    agentwire.CodeFailedPrecondition,
		Message: fmt.Sprintf("certificate %q is not managed per domain: %s", name, reason),
	}
}
