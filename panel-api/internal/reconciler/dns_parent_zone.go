package reconciler

import (
	"context"
	"sync"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnscompile"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnsparent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2846: a subdomain's DNS records published in its parent's zone.
//
// Storage never changes: the subdomain keeps its own zone and record rows.
// What moves is where they are live, recorded in dns_zones.published_in_zone_id.
// The rule that keeps every name answered:
//
//   - merge: the parent is pushed WITH the child first; only then is the
//     child's own PowerDNS zone removed and the column set;
//   - un-merge: the child's own zone is pushed first; only then does the
//     column clear and the parent drop the child on its next tick.

// parentDeps are the stores the parent-zone decision reads.
func (r *Reconciler) parentDeps() dnsparent.Deps {
	return dnsparent.Deps{
		Domains:  r.domains,
		Zones:    r.dnsZones,
		Records:  r.dnsRecords,
		Children: r.domains,
		DefaultInParent: func(ctx context.Context) (bool, error) {
			srv, err := r.settingsGet(ctx)
			if err != nil {
				return false, err
			}
			return srv != nil && srv.DNSSubdomainInParentZone, nil
		},
	}
}

// parentLockKey is the zone id a pass serialises on: the zone that carries
// the records. A zone that rides in a parent's push (or is about to) shares
// the parent's lock, so it cannot re-create its own PowerDNS zone between the
// parent's delete and the column write.
func (r *Reconciler) parentLockKey(zone *models.DNSZone, dec dnsparent.Decision) string {
	if zone.PublishedInZoneID != nil {
		return *zone.PublishedInZoneID
	}
	if dec.Status == dnsparent.StatusMerged && dec.TargetZone != nil {
		return dec.TargetZone.ID
	}
	return zone.ID
}

// lockZone takes the in-process lock for a zone id and returns its release.
func (r *Reconciler) lockZone(id string) func() {
	v, _ := r.dnsParentLocks.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// takeOverChildren runs after the parent's push succeeded or was skipped as
// unchanged, so the child's records are known to be live in the parent. For
// each child whose Decision targets the parent and is not yet recorded there,
// it removes the child's own PowerDNS zone (fine if absent) and records the
// move. A failed delete leaves the column unset; the next tick retries.
func (r *Reconciler) takeOverChildren(ctx context.Context, parent *models.DNSZone, kids []dnsparent.Merged) {
	for _, k := range kids {
		if !k.ViaDecision {
			continue
		}
		if k.Zone.PublishedInZoneID != nil && *k.Zone.PublishedInZoneID == parent.ID {
			continue
		}
		name, ok := dnscompile.NormalizeName(k.Zone.Name)
		if !ok {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := r.agent.Call(cctx, "dns.zone.delete", map[string]string{"zone": name})
		cancel()
		if err != nil {
			r.log.Warn("dns parent zone: remove the subdomain's own zone failed", "zone", name, "err", err)
			continue
		}
		pid := parent.ID
		if err := r.dnsZones.SetPublishedIn(ctx, k.Zone.ID, &pid); err != nil {
			r.log.Error("dns parent zone: record published-in failed", "zone", name, "err", err)
		}
	}
}
