package authz

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
)

func TestDecisions(t *testing.T) {
	admin := Caller{UserID: "adm", IsAdmin: true}
	alice := Caller{UserID: "alice"}
	nobody := Caller{}
	actAs := FromClaims(&auth.AccessClaims{UserID: "alice", ImpersonatedBy: "adm", ImpersonatorIsAdmin: true})

	for _, tc := range []struct {
		name   string
		c      Caller
		target string
		want   bool
	}{
		{"admin, any account", admin, "bob", true},
		{"owner", alice, "alice", true},
		{"another tenant", alice, "bob", false},
		{"empty target", alice, "", false},
		{"no identity, empty target", nobody, "", false},
		{"no identity", nobody, "bob", false},
		{"act-as decides for the target", actAs, "alice", true},
		{"act-as is not admin", actAs, "bob", false},
		{"reseller can act on own account only", Caller{UserID: "reseller", IsReseller: true}, "reseller", true},
		{"reseller cannot act on its own customer's account", Caller{UserID: "reseller", IsReseller: true}, "01J-CUSTOMER-OF-RESELLER", false},
	} {
		if got := CanActOnUser(tc.c, tc.target); got != tc.want {
			t.Errorf("CanActOnUser %s = %v, want %v", tc.name, got, tc.want)
		}
		if got := CanActOnResource(tc.c, tc.target); got != tc.want {
			t.Errorf("CanActOnResource %s = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCanManageServer(t *testing.T) {
	actAs := FromClaims(&auth.AccessClaims{UserID: "alice", ImpersonatedBy: "adm", ImpersonatorIsAdmin: true})
	for _, tc := range []struct {
		name string
		c    Caller
		want bool
	}{
		{"admin", Caller{UserID: "adm", IsAdmin: true}, true},
		{"tenant", Caller{UserID: "alice"}, false},
		{"zero-value Caller", Caller{}, false},
		{"act-as is the tenant", actAs, false},
	} {
		if got := CanManageServer(tc.c); got != tc.want {
			t.Errorf("CanManageServer %s = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCanBypassTenantPHPPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Caller
		want bool
	}{
		{"admin", Caller{UserID: "adm", IsAdmin: true}, true},
		{"tenant", Caller{UserID: "alice"}, false},
		{"admin act-as", FromClaims(&auth.AccessClaims{UserID: "alice", ImpersonatedBy: "adm", ImpersonatorIsAdmin: true}), true},
		{"non-admin act-as", FromClaims(&auth.AccessClaims{UserID: "alice", ImpersonatedBy: "reseller"}), false},
		{"zero-value Caller", Caller{}, false},
	} {
		if got := CanBypassTenantPHPPolicy(tc.c); got != tc.want {
			t.Errorf("CanBypassTenantPHPPolicy %s = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCanRepairSiteFiles(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller Caller
		want   bool
	}{
		{"admin", Caller{IsAdmin: true}, true},
		{"admin acting as customer", Caller{ImpersonatedBy: "admin", ImpersonatorIsAdmin: true}, true},
		{"owner", Caller{UserID: "owner"}, false},
		{"reseller acting as customer", Caller{IsReseller: true, ImpersonatedBy: "reseller"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanRepairSiteFiles(tc.caller); got != tc.want {
				t.Fatalf("CanRepairSiteFiles()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestCanCleanSiteDatabase(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller Caller
		want   bool
	}{
		{"admin", Caller{IsAdmin: true}, true},
		{"admin acting as owner", Caller{ImpersonatedBy: "admin", ImpersonatorIsAdmin: true}, true},
		{"owner", Caller{UserID: "owner"}, false},
		{"reseller acting as owner", Caller{ImpersonatedBy: "reseller"}, false},
		{"missing impersonator", Caller{ImpersonatorIsAdmin: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanCleanSiteDatabase(tc.caller); got != tc.want {
				t.Fatalf("CanCleanSiteDatabase()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestListScope(t *testing.T) {
	for _, tc := range []struct {
		name       string
		caller     Caller
		own, other string
		all        bool
	}{
		{"admin", Caller{UserID: "adm", IsAdmin: true}, "alice", "bob", true},
		{"tenant", Caller{UserID: "alice"}, "alice", "bob", false},
		{"reseller has only its own account", Caller{UserID: "reseller", IsReseller: true}, "reseller", "customer-of-reseller", false},
		{"no identity", Caller{}, "", "bob", false},
	} {
		s := ListScope(tc.caller)
		unexpectedOther := s.Includes(tc.other) && !tc.all
		missingOwn := tc.own != "" && !s.Includes(tc.own)
		if s.All != tc.all || missingOwn || unexpectedOther || (!tc.all && s.Includes("")) {
			t.Errorf("%s scope = %+v", tc.name, s)
		}
	}
}

func TestFromClaims(t *testing.T) {
	if c := FromClaims(nil); c != (Caller{}) {
		t.Errorf("nil claims = %+v", c)
	}
	c := FromClaims(&auth.AccessClaims{UserID: "u", IsAdmin: true, IsReseller: true, ImpersonatedBy: "a", ImpersonatorIsAdmin: true, Source: auth.SourceUserAPIToken})
	if c.UserID != "u" || !c.IsAdmin || !c.IsReseller || c.ImpersonatedBy != "a" || !c.ImpersonatorIsAdmin || c.Source != auth.SourceUserAPIToken {
		t.Errorf("FromClaims = %+v", c)
	}
}

func TestCanManageCustomers(t *testing.T) {
	tests := []struct {
		name   string
		caller Caller
		want   bool
	}{
		{"reseller", Caller{IsReseller: true}, true},
		{"admin", Caller{IsAdmin: true, IsReseller: true}, false},
		{"tenant", Caller{}, false},
		{"impersonated reseller", Caller{IsReseller: true, ImpersonatedBy: "admin"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CanManageCustomers(tt.caller); got != tt.want {
				t.Fatalf("CanManageCustomers() = %v, want %v", got, tt.want)
			}
		})
	}
}
