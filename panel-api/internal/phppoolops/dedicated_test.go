package phppoolops

import (
	"fmt"
	"reflect"
	"testing"
)

func u32(v uint32) *uint32 { return &v }

func TestDedicatedCPUPercent(t *testing.T) {
	cases := []struct {
		name     string
		eff      uint32
		explicit *uint32
		want     uint32
		wantErr  bool
	}{
		{"default, half of 80", 80, nil, 40, false},
		{"default, odd quota rounds down", 75, nil, 37, false},
		{"default, quota 1 keeps 1", 1, nil, 1, false},
		{"default, no quota is 100", 0, nil, 100, false},
		{"explicit within quota", 80, u32(60), 60, false},
		{"explicit equal to quota", 80, u32(80), 80, false},
		{"explicit above quota", 80, u32(81), 0, true},
		{"explicit zero", 80, u32(0), 0, true},
		{"no quota: explicit above the maximum", 0, u32(10001), 0, true},
		{"no quota: explicit at the maximum", 0, u32(10000), 10000, false},
		{"no quota: explicit 1", 0, u32(1), 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DedicatedCPUPercent(tc.eff, tc.explicit)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("got %d, want %d", got, tc.want)
			}
		})
	}
}

// Defaults: pool cap 20, site cap 10 (half), floor 4. Only one site per account
// can be dedicated (plans/2680-dedicated-master.md decision 2).
func TestAllocateWorkers_DefaultsAllowOneDedicated(t *testing.T) {
	sites := []SiteReq{
		{DomainID: "B", Dedicated: true},
		{DomainID: "A", Dedicated: true},
		{DomainID: "C"},
	}
	got := AllocateWorkers(20, sites)
	// A (lower ID) is served first: 20-10 = 10 >= 4 accepted. B: 10-10 = 0 < 4 rejected.
	if !reflect.DeepEqual(got.Rejected, []string{"B"}) {
		t.Fatalf("Rejected = %v, want [B]", got.Rejected)
	}
	if got.Caps["A"] != 10 {
		t.Errorf("A cap = %d, want 10 (its dedicated master)", got.Caps["A"])
	}
	if got.AccountProcessMax != 10 {
		t.Errorf("AccountProcessMax = %d, want 10", got.AccountProcessMax)
	}
	if got.Caps["B"] < 1 || got.Caps["C"] < 1 {
		t.Errorf("section caps must be >= 1: %v", got.Caps)
	}
}

func TestAllocateWorkers_NoDedicatedSitesKeepsWholePool(t *testing.T) {
	got := AllocateWorkers(20, []SiteReq{{DomainID: "A"}, {DomainID: "B", PkgSiteMax: 3}})
	if got.AccountProcessMax != 20 {
		t.Errorf("AccountProcessMax = %d, want 20", got.AccountProcessMax)
	}
	if got.Rejected == nil || len(got.Rejected) != 0 {
		t.Errorf("Rejected = %#v, want an empty non-nil slice", got.Rejected)
	}
}

func TestAllocateWorkers_SmallPoolRejectsEveryDedicated(t *testing.T) {
	for poolCap := uint32(0); poolCap <= 4; poolCap++ {
		got := AllocateWorkers(poolCap, []SiteReq{{DomainID: "A", Dedicated: true, Override: u32(1)}})
		if len(got.Rejected) != 1 {
			t.Errorf("poolCap %d: want the dedicated site rejected, got %+v", poolCap, got)
		}
	}
}

func TestAllocateWorkers_OverrideBiggerThanBudgetIsClamped(t *testing.T) {
	// A dedicated cap above the pool total is clamped to the budget by
	// SiteMaxChildren, and then the account floor rejects it.
	got := AllocateWorkers(20, []SiteReq{{DomainID: "A", Dedicated: true, Override: u32(500)}})
	if !reflect.DeepEqual(got.Rejected, []string{"A"}) {
		t.Fatalf("Rejected = %v, want [A]", got.Rejected)
	}
}

// Table-driven invariants over a grid of pool caps and site mixes.
func TestAllocateWorkers_Invariants(t *testing.T) {
	overrides := []*uint32{nil, u32(1), u32(3), u32(10), u32(40)}
	for poolCap := uint32(0); poolCap <= 40; poolCap++ {
		for n := 0; n <= 4; n++ {
			for mask := 0; mask < (1 << n); mask++ {
				for oi := range overrides {
					var sites []SiteReq
					for i := 0; i < n; i++ {
						sites = append(sites, SiteReq{
							DomainID:   fmt.Sprintf("D%d", i),
							Dedicated:  mask&(1<<i) != 0,
							PkgSiteMax: uint32(i) * 2,
							Override:   overrides[(oi+i)%len(overrides)],
						})
					}
					name := fmt.Sprintf("cap=%d n=%d mask=%b oi=%d", poolCap, n, mask, oi)
					got := AllocateWorkers(poolCap, sites)
					again := AllocateWorkers(poolCap, sites)
					if !reflect.DeepEqual(got, again) {
						t.Fatalf("%s: not deterministic", name)
					}
					var dedSum uint32
					for _, s := range sites {
						if !s.Dedicated {
							continue
						}
						if !contains(got.Rejected, s.DomainID) {
							dedSum += got.Caps[s.DomainID]
						}
					}
					if dedSum+got.AccountProcessMax > poolCap {
						t.Fatalf("%s: dedicated %d + account %d > pool %d", name, dedSum, got.AccountProcessMax, poolCap)
					}
					if poolCap >= DedicatedAccountFloor && got.AccountProcessMax < DedicatedAccountFloor {
						t.Fatalf("%s: account process_max %d below floor", name, got.AccountProcessMax)
					}
					if got.Rejected == nil {
						t.Fatalf("%s: Rejected is nil", name)
					}
					for _, s := range sites {
						if got.Caps[s.DomainID] < 1 && poolCap >= 1 {
							t.Fatalf("%s: site %s cap %d < 1", name, s.DomainID, got.Caps[s.DomainID])
						}
					}
				}
			}
		}
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
