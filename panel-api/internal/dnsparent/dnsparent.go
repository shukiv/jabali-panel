// Package dnsparent decides whether a subdomain's DNS records are published
// in its parent's PowerDNS zone instead of a zone of its own (GH #2846).
//
// Storage never changes: the subdomain keeps its own dns_zones and dns_records
// rows. Only publishing moves, and Decide says where. It reads the stores
// through narrow interfaces and has no side effects, so the reconciler, the
// ACME hook and the API all ask the same question.
package dnsparent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnscompile"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Status values of a Decision.
const (
	StatusMerged  = "merged"
	StatusOwnZone = "own_zone"
)

// Reason codes of an own_zone Decision. The first failing rule wins, in this
// order. ReasonParentNotEligible says nothing else about the other account.
const (
	ReasonOff               = "off"
	ReasonNoParent          = "no_parent"
	ReasonParentNotEligible = "parent_not_eligible"
	ReasonParentDNSOff      = "parent_dns_off"
	ReasonParentPending     = "parent_pending"
	ReasonChildPending      = "child_pending"
	ReasonChildDNSOff       = "child_dns_off"
	ReasonDNSSECOn          = "dnssec_on"
	ReasonDelegated         = "delegated"
	ReasonNameConflict      = "name_conflict"
)

// Deps are the stores Decide reads.
type Deps struct {
	Domains interface {
		FindByID(ctx context.Context, id string) (*models.Domain, error)
		FindByName(ctx context.Context, name string) (*models.Domain, error)
	}
	Zones interface {
		FindByID(ctx context.Context, id string) (*models.DNSZone, error)
		FindByDomainID(ctx context.Context, domainID string) (*models.DNSZone, error)
	}
	Records interface {
		ListByZoneID(ctx context.Context, zoneID string) ([]models.DNSRecord, error)
	}
	// Children lists the domains below a name. Only MergeChildren needs it.
	Children interface {
		FindStrictSubdomains(ctx context.Context, name string) ([]models.Domain, error)
	}
	// DefaultInParent reads the server default for domains on "Default".
	DefaultInParent func(ctx context.Context) (bool, error)
}

// Decision is where a domain's records are published.
type Decision struct {
	Wanted bool
	// Status is StatusMerged or StatusOwnZone.
	Status string
	// TargetZone and TargetDomain are the zone whose push carries the
	// records, set when Status is StatusMerged. With nested subdomains this is
	// the end of the chain, not the nearest hosted ancestor.
	TargetZone   *models.DNSZone
	TargetDomain *models.Domain
	// Reason is the rule code that kept the domain in its own zone.
	Reason string
}

// Decide says where child's records are published. A repository error is
// returned as an error: the caller keeps the current state and never moves a
// zone on a half-read answer.
func Decide(ctx context.Context, deps Deps, child *models.Domain) (Decision, error) {
	d, _, err := decide(ctx, deps, child)
	return d, err
}

// decide also returns the zones whose compiled records sit in the target's
// push ahead of child's (the target itself and merged ancestors in between),
// which the name-conflict rule checks.
func decide(ctx context.Context, deps Deps, child *models.Domain) (Decision, []*models.DNSZone, error) {
	own := func(wanted bool, reason string) (Decision, []*models.DNSZone, error) {
		return Decision{Wanted: wanted, Status: StatusOwnZone, Reason: reason}, nil, nil
	}

	wanted := false
	if child.DNSInParentZone != nil {
		wanted = *child.DNSInParentZone
	} else if deps.DefaultInParent != nil {
		v, err := deps.DefaultInParent(ctx)
		if err != nil {
			return Decision{}, nil, fmt.Errorf("read server default: %w", err)
		}
		wanted = v
	}
	if !wanted {
		return own(false, ReasonOff)
	}

	// The nearest hosted ancestor decides, as domainops.ParentCovers does.
	var anc *models.Domain
	for _, name := range domainops.AncestorDomains(domainops.NormalizeDomainName(child.Name)) {
		p, err := deps.Domains.FindByName(ctx, name)
		if errors.Is(err, repository.ErrNotFound) || (err == nil && p == nil) {
			continue
		}
		if err != nil {
			return Decision{}, nil, fmt.Errorf("find ancestor %s: %w", name, err)
		}
		anc = p
		break
	}
	if anc == nil {
		return own(true, ReasonNoParent)
	}
	// Never across accounts, even when the parent allows subdomain delegation.
	if anc.UserID != child.UserID {
		return own(true, ReasonParentNotEligible)
	}

	ancZone, err := deps.Zones.FindByDomainID(ctx, anc.ID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return Decision{}, nil, fmt.Errorf("find zone of %s: %w", anc.Name, err)
	}
	if anc.DNSDisabled || ancZone == nil || err != nil || !ancZone.IsEnabled {
		return own(true, ReasonParentDNSOff)
	}
	if !domainops.OwnershipVerified(anc) {
		return own(true, ReasonParentPending)
	}
	if !domainops.OwnershipVerified(child) {
		return own(true, ReasonChildPending)
	}

	childZone, err := deps.Zones.FindByDomainID(ctx, child.ID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return Decision{}, nil, fmt.Errorf("find zone of %s: %w", child.Name, err)
	}
	if child.DNSDisabled || childZone == nil || err != nil || !childZone.IsEnabled {
		return own(true, ReasonChildDNSOff)
	}
	if child.DNSSECEnabled {
		return own(true, ReasonDNSSECOn)
	}

	childRecs, err := deps.Records.ListByZoneID(ctx, childZone.ID)
	if err != nil {
		return Decision{}, nil, fmt.Errorf("list records of %s: %w", child.Name, err)
	}
	if hasApexNS(childZone.Name, childRecs) {
		return own(true, ReasonDelegated)
	}

	// Follow a merged ancestor to the zone its records are published in.
	target, targetDomain := ancZone, anc
	holders := []*models.DNSZone{ancZone}
	ancDec, ancHolders, err := decide(ctx, deps, anc)
	if err != nil {
		return Decision{}, nil, err
	}
	if ancDec.Status == StatusMerged {
		target, targetDomain = ancDec.TargetZone, ancDec.TargetDomain
		holders = append(append([]*models.DNSZone{}, ancHolders...), ancZone)
	}

	for _, z := range holders {
		recs, err := deps.Records.ListByZoneID(ctx, z.ID)
		if err != nil {
			return Decision{}, nil, fmt.Errorf("list records of zone %s: %w", z.Name, err)
		}
		if _, conflict := dnscompile.MergeChild(dnscompile.Compile(z, recs, nil), apexName(childZone), nil); conflict != "" {
			return own(true, ReasonNameConflict)
		}
	}

	return Decision{Wanted: true, Status: StatusMerged, TargetZone: target, TargetDomain: targetDomain}, holders, nil
}

// hasApexNS reports whether a zone holds an NS record of its own at the apex
// (a managed NS row is regenerated by the compile, so it is not a delegation).
func hasApexNS(zoneName string, recs []models.DNSRecord) bool {
	apex := strings.ToLower(strings.TrimSuffix(zoneName, "."))
	for _, r := range recs {
		if !strings.EqualFold(r.Type, "NS") || r.Managed {
			continue
		}
		n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(r.Name), "."))
		if n == "@" || n == "" || n == apex {
			return true
		}
	}
	return false
}

// apexName is the zone apex as the compile writes it (punycode for an IDN).
func apexName(z *models.DNSZone) string {
	name := strings.TrimSuffix(z.Name, ".")
	if n, ok := dnscompile.NormalizeName(name); ok {
		return n
	}
	return name
}

// Gated reports whether a domain publishes nothing now: its owner has not
// proven the name, or its DNS is off. A gated child drops out of its parent's
// push.
func Gated(d *models.Domain, z *models.DNSZone) bool {
	return !domainops.OwnershipVerified(d) || d.DNSDisabled || !z.IsEnabled
}

// Merged is one child whose records ride in a parent's push.
type Merged struct {
	Domain *models.Domain
	Zone   *models.DNSZone
	// ViaDecision is true when the child's Decision targets this parent, and
	// false when it is only kept here until its own zone is published again.
	ViaDecision bool
}

// MergeChildren folds into base (the parent zone's own compiled records) the
// compiled records of every child that Decide sends to parent, plus every
// child still recorded as published in parent that is not gated. Children go
// in zone-name order, so the push hash is stable. A child whose names collide
// with what is already there is left out.
//
// An error means the answer is unknown: the caller must not push parent, or a
// child that is live only in parent would drop out of DNS.
func MergeChildren(ctx context.Context, deps Deps, parent *models.DNSZone, base []dnscompile.Record, srv *models.ServerSettings) ([]dnscompile.Record, []Merged, error) {
	if deps.Children == nil {
		return base, nil, nil
	}
	subs, err := deps.Children.FindStrictSubdomains(ctx, parent.Name)
	if err != nil {
		return nil, nil, fmt.Errorf("list subdomains of %s: %w", parent.Name, err)
	}
	// Only a child of the parent's own account rides in the parent's zone, as
	// Decide requires. A child recorded here whose owner (or the parent's) has
	// changed since drops out at once: its own pass republishes its zone.
	parentDomain, err := deps.Domains.FindByID(ctx, parent.DomainID)
	if err != nil {
		return nil, nil, fmt.Errorf("find domain of zone %s: %w", parent.Name, err)
	}
	var cands []Merged
	for i := range subs {
		c := &subs[i]
		if c.UserID != parentDomain.UserID {
			continue
		}
		cz, err := deps.Zones.FindByDomainID(ctx, c.ID)
		if errors.Is(err, repository.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("find zone of %s: %w", c.Name, err)
		}
		dec, err := Decide(ctx, deps, c)
		if err != nil {
			return nil, nil, err
		}
		via := dec.Status == StatusMerged && dec.TargetZone != nil && dec.TargetZone.ID == parent.ID
		kept := cz.PublishedInZoneID != nil && *cz.PublishedInZoneID == parent.ID && !Gated(c, cz)
		if via || kept {
			cands = append(cands, Merged{Domain: c, Zone: cz, ViaDecision: via})
		}
	}
	// Shallowest first, so an ancestor merges before its descendants and a
	// descendant's records are checked against the ancestor's, never the
	// other way round. Then by name, so the push hash is stable.
	sort.Slice(cands, func(i, j int) bool {
		li, lj := strings.Count(cands[i].Zone.Name, "."), strings.Count(cands[j].Zone.Name, ".")
		if li != lj {
			return li < lj
		}
		return cands[i].Zone.Name < cands[j].Zone.Name
	})

	out := base
	merged := make([]Merged, 0, len(cands))
	for _, m := range cands {
		rows, err := deps.Records.ListByZoneID(ctx, m.Zone.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("list records of %s: %w", m.Zone.Name, err)
		}
		next, conflict := dnscompile.MergeChild(out, apexName(m.Zone), dnscompile.Compile(m.Zone, rows, srv))
		if conflict != "" {
			if m.Zone.PublishedInZoneID != nil && *m.Zone.PublishedInZoneID == parent.ID {
				// Its own zone is gone, so leaving it out would unpublish it.
				// Push nothing until its own decision (name_conflict) moves it
				// back to a zone of its own.
				return nil, nil, fmt.Errorf("zone %s is published in %s but its names collide with %s", m.Zone.Name, parent.Name, conflict)
			}
			continue
		}
		out = next
		merged = append(merged, m)
	}
	return out, merged, nil
}

// LiveZone returns the zone whose push carries zone's records right now: the
// zone itself, or the zone it is published in. The ACME hook pushes this one.
func LiveZone(ctx context.Context, deps Deps, zone *models.DNSZone) (*models.DNSZone, error) {
	if zone.PublishedInZoneID == nil {
		return zone, nil
	}
	p, err := deps.Zones.FindByID(ctx, *zone.PublishedInZoneID)
	if err != nil {
		return nil, fmt.Errorf("find zone %s that carries %s: %w", *zone.PublishedInZoneID, zone.Name, err)
	}
	return p, nil
}

// CompileLive compiles the zone that carries target's records, children
// included. It is the one compile the reconciler's push and the ACME hook's
// push both use.
func CompileLive(ctx context.Context, deps Deps, live *models.DNSZone, srv *models.ServerSettings) ([]dnscompile.Record, []Merged, error) {
	rows, err := deps.Records.ListByZoneID(ctx, live.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("list records of %s: %w", live.Name, err)
	}
	return MergeChildren(ctx, deps, live, dnscompile.Compile(live, rows, srv), srv)
}

// Setting names as the API and the CLI show them.
const (
	SettingDefault = "default"
	SettingYes     = "yes"
	SettingNo      = "no"
)

// Report states, besides StatusMerged and StatusOwnZone: the decision and where
// the records are live disagree, so a move is in progress.
const StatusMoving = "moving"

// SettingName is the wire name of a domain's tri-state.
func SettingName(v *bool) string {
	switch {
	case v == nil:
		return SettingDefault
	case *v:
		return SettingYes
	default:
		return SettingNo
	}
}

// ParseSetting is the inverse of SettingName; ok is false for anything else.
func ParseSetting(name string) (v *bool, ok bool) {
	switch name {
	case SettingDefault:
		return nil, true
	case SettingYes:
		t := true
		return &t, true
	case SettingNo:
		f := false
		return &f, true
	}
	return nil, false
}

// Report is what the API and the CLI show for one domain.
type Report struct {
	Setting       string  `json:"setting"`
	ServerDefault bool    `json:"server_default"`
	Status        string  `json:"status"`
	Parent        *string `json:"parent"`
	Reason        *string `json:"reason"`
}

// Describe reports where d's records are published: the setting, the status
// (own_zone, merged, or moving while the decision and the zone row disagree),
// the parent zone name when it belongs to the same account, and the reason
// code when the domain keeps its own zone. deps.DefaultInParent must return
// serverDefault.
func Describe(ctx context.Context, deps Deps, d *models.Domain, serverDefault bool) (*Report, error) {
	dec, err := Decide(ctx, deps, d)
	if err != nil {
		return nil, err
	}
	// Where the records are live now: the zone row says so.
	var liveIn *string
	if z, err := deps.Zones.FindByDomainID(ctx, d.ID); err == nil {
		liveIn = z.PublishedInZoneID
	} else if !errors.Is(err, repository.ErrNotFound) {
		return nil, err
	}

	out := &Report{Setting: SettingName(d.DNSInParentZone), ServerDefault: serverDefault, Status: StatusOwnZone}
	switch {
	case dec.Status == StatusMerged && liveIn != nil && *liveIn == dec.TargetZone.ID:
		out.Status = StatusMerged
	case dec.Status == StatusMerged || liveIn != nil:
		out.Status = StatusMoving
	}
	if dec.Reason != "" {
		r := dec.Reason
		out.Reason = &r
	}

	// Name the parent only when it belongs to the same account.
	switch {
	case dec.Status == StatusMerged:
		if dec.TargetDomain != nil && dec.TargetDomain.UserID == d.UserID {
			n := dec.TargetZone.Name
			out.Parent = &n
		}
	case liveIn != nil:
		if pz, err := deps.Zones.FindByID(ctx, *liveIn); err == nil {
			if pd, err := deps.Domains.FindByID(ctx, pz.DomainID); err == nil && pd.UserID == d.UserID {
				n := pz.Name
				out.Parent = &n
			}
		}
	}
	return out, nil
}
