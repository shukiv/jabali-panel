package phppoolops

import (
	"fmt"
	"sort"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/limits"
)

// Dedicated per-site PHP masters (GH #2680 phase 2). A dedicated domain runs its
// own php-fpm master inside the account's slice. The worker total stays the
// package cap, so the masters and the account master split one budget.

// DedicatedAccountFloor is the least pm.max_children the account master keeps
// (decision 2). Two min-2 sections cannot be kept apart below it.
const DedicatedAccountFloor uint32 = 4

// DedicatedCPUPercent is the CPU cap of a dedicated master (decision 1).
// eff is the account's effective CPU quota (package plus per-user override);
// 0 means unlimited. explicit is the admin's value, nil for the default. The
// default is half the account's quota (at least 1), or 100 when it has none.
// An explicit value is 1..eff, or 1..limits.MaxCPUQuotaPercent when eff is 0.
func DedicatedCPUPercent(eff uint32, explicit *uint32) (uint32, error) {
	if explicit == nil {
		if eff == 0 {
			return 100, nil
		}
		v := eff / 2
		if v < 1 {
			v = 1
		}
		return v, nil
	}
	max := eff
	if eff == 0 {
		max = limits.MaxCPUQuotaPercent
	}
	if *explicit < 1 || *explicit > max {
		return 0, fmt.Errorf("cpu_quota_percent must be 1..%d", max)
	}
	return *explicit, nil
}

// SiteReq is one domain bound to a pool, as AllocateWorkers sees it.
type SiteReq struct {
	DomainID   string
	Dedicated  bool
	PkgSiteMax uint32
	Override   *uint32
}

// Allocation is the worker split of one pool.
type Allocation struct {
	// AccountProcessMax is the account master's pm.max_children: what the
	// section sites share.
	AccountProcessMax uint32
	// Caps is each site's pm.max_children: a dedicated master's cap for an
	// accepted dedicated site, a section cap for every other site (Rejected
	// included). Every cap is at least 1.
	Caps map[string]uint32
	// Rejected lists dedicated sites that got no master: their cap would have
	// pushed the account master below DedicatedAccountFloor. They stay sections.
	// Never nil.
	Rejected []string
}

// AllocateWorkers splits poolCap between dedicated masters and the account
// master (decision 2). Dedicated sites are served first, in domain ID order,
// each at SiteMaxChildren(poolCap, ...). A dedicated site whose cap would leave
// less than DedicatedAccountFloor for the account is Rejected. The rest share
// what is left: their section caps come from SiteMaxChildren(remaining, ...).
//
// Invariants: sum(dedicated caps) + AccountProcessMax <= poolCap; if
// poolCap >= DedicatedAccountFloor then AccountProcessMax >= DedicatedAccountFloor;
// the result is deterministic for the same input.
func AllocateWorkers(poolCap uint32, sites []SiteReq) Allocation {
	ded := make([]SiteReq, 0, len(sites))
	var sect []SiteReq
	for _, s := range sites {
		if s.Dedicated {
			ded = append(ded, s)
		} else {
			sect = append(sect, s)
		}
	}
	sort.SliceStable(ded, func(i, j int) bool { return ded[i].DomainID < ded[j].DomainID })

	out := Allocation{Caps: map[string]uint32{}, Rejected: []string{}}
	remaining := poolCap
	for _, s := range ded {
		cap := SiteMaxChildren(poolCap, s.PkgSiteMax, s.Override)
		if remaining < cap || remaining-cap < DedicatedAccountFloor {
			out.Rejected = append(out.Rejected, s.DomainID)
			sect = append(sect, s) // shares the remaining budget as a section
			continue
		}
		out.Caps[s.DomainID] = cap
		remaining -= cap
	}
	out.AccountProcessMax = remaining
	for _, s := range sect {
		out.Caps[s.DomainID] = SiteMaxChildren(remaining, s.PkgSiteMax, s.Override)
	}
	return out
}
