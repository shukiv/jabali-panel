package cpanel

import (
	"context"
	"net/netip"
	"os"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/dnsverify"
)

// SourceHosting tells ImportDomainsWith where a domain's DNS and mail really
// live, so the import doesn't take over what the source server never hosted:
//   - DNS: a domain whose public nameservers are neither the source zone's nor
//     this server's is created "DNS hosted elsewhere" (dns_disabled), with no
//     zone here. Otherwise this server's recursor answers from a zone nobody
//     queries, and the box sees records the world doesn't.
//   - Mail: a domain whose MX all point away from the source server and this
//     one gets mail provider "custom": the source zone's mail records are kept
//     as the domain's own, and Jabali is not its mail server.
//
// Every check needs a definitive answer; anything inconclusive keeps the
// historical import (DNS and mail here).
type SourceHosting struct {
	// ImportsDNS: the plan imports the source zone. Without it a domain whose
	// DNS is here would lose its external MX, so mail stays as before.
	ImportsDNS bool
	ServerNS   []string // this server's nameserver names
	ServerIPs  []string // this server's public addresses
}

// Public DNS lookups; vars so tests answer them.
var (
	lookupNS   = dnsverify.LookupNSExternal
	lookupMX   = dnsverify.LookupMXExternal
	lookupHost = dnsverify.LookupHostExternalResult
)

// sourceZone is what the hosting checks read from a source zone file.
type sourceZone struct {
	apexNS    map[string]bool     // nameservers the source zone names
	mx        []string            // MX targets
	addrs     map[string][]string // in-zone A/AAAA by name
	sourceIPs map[string]bool     // the apex A/AAAA: the source server
}

func readSourceZone(zonePath, domain string) (sourceZone, bool) {
	z := sourceZone{apexNS: map[string]bool{}, addrs: map[string][]string{}, sourceIPs: map[string]bool{}}
	f, err := os.Open(zonePath)
	if err != nil {
		return z, false
	}
	defer f.Close()
	zone, _, ok := ParseBINDZone(f, domain)
	if !ok {
		return z, false
	}
	origin := hostKey(zone.Origin)
	for _, r := range zone.Records {
		name := hostKey(r.Name)
		switch r.Type {
		case "NS":
			if name == origin {
				z.apexNS[hostKey(expandOwner(r.Content, zone.Origin))] = true
			}
		case "MX":
			z.mx = append(z.mx, hostKey(r.Content))
		case "A", "AAAA":
			addr := canonicalIP(r.Content)
			z.addrs[name] = append(z.addrs[name], addr)
			if name == origin {
				z.sourceIPs[addr] = true
			}
		}
	}
	return z, true
}

// dnsElsewhere reports whether the domain's public delegation names none of
// the source zone's nameservers and none of this server's, returning the
// public nameservers.
func (h *SourceHosting) dnsElsewhere(ctx context.Context, z sourceZone, domain string) ([]string, bool) {
	if len(z.apexNS) == 0 {
		return nil, false // the source zone names no nameservers to compare
	}
	public, queried := lookupNS(ctx, domain)
	if !queried || len(public) == 0 {
		return nil, false
	}
	ours := map[string]bool{}
	for _, ns := range h.ServerNS {
		ours[hostKey(ns)] = true
	}
	for _, ns := range public {
		if k := hostKey(ns); z.apexNS[k] || ours[k] {
			return public, false
		}
	}
	return public, true
}

// mailElsewhere reports whether every MX target of the domain resolves away
// from the source server and this one, returning the targets. With DNS here
// the source zone's MX is what will be served, and an in-zone target resolves
// from the zone; with DNS elsewhere both come from public DNS.
func (h *SourceHosting) mailElsewhere(ctx context.Context, z sourceZone, domain string, dnsElsewhere bool) ([]string, bool) {
	targets := z.mx
	if dnsElsewhere {
		public, queried := lookupMX(ctx, domain)
		if !queried {
			return nil, false
		}
		targets = public
	}
	if len(targets) == 0 {
		return nil, false
	}
	onBox := map[string]bool{}
	for ip := range z.sourceIPs {
		onBox[ip] = true
	}
	for _, ip := range h.ServerIPs {
		onBox[canonicalIP(ip)] = true
	}
	origin := hostKey(domain)
	for _, t := range targets {
		t = hostKey(t)
		if t == "" {
			return nil, false // null MX: the domain takes no mail
		}
		var addrs []string
		if !dnsElsewhere && (t == origin || strings.HasSuffix(t, "."+origin)) {
			addrs = z.addrs[t]
		} else {
			var queried bool
			addrs, queried = lookupHost(ctx, t)
			if !queried {
				return nil, false
			}
		}
		if len(addrs) == 0 {
			return nil, false // can't tell where it points
		}
		for _, a := range addrs {
			if onBox[canonicalIP(a)] {
				return nil, false
			}
		}
	}
	return targets, true
}

func hostKey(s string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
}

func canonicalIP(s string) string {
	if p, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
		return p.Unmap().String()
	}
	return strings.TrimSpace(s)
}
