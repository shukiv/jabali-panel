package authz

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
)

func TestDecisions(t *testing.T) {
	admin := Caller{UserID: "adm", IsAdmin: true}
	alice := Caller{UserID: "alice"}
	nobody := Caller{}
	actAs := FromClaims(&auth.AccessClaims{UserID: "alice", ImpersonatedBy: "adm"})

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
	actAs := FromClaims(&auth.AccessClaims{UserID: "alice", ImpersonatedBy: "adm"})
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
	actAs := FromClaims(&auth.AccessClaims{UserID: "alice", ImpersonatedBy: "adm"})
	for _, tc := range []struct {
		name string
		c    Caller
		want bool
	}{
		{"admin", Caller{UserID: "adm", IsAdmin: true}, true},
		{"tenant", Caller{UserID: "alice"}, false},
		{"act-as", actAs, true},
		{"zero-value Caller", Caller{}, false},
	} {
		if got := CanBypassTenantPHPPolicy(tc.c); got != tc.want {
			t.Errorf("CanBypassTenantPHPPolicy %s = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestListScope(t *testing.T) {
	if s := ListScope(Caller{UserID: "adm", IsAdmin: true}); !s.All || !s.Includes("anyone") {
		t.Errorf("admin scope = %+v", s)
	}
	s := ListScope(Caller{UserID: "alice"})
	if s.All || !s.Includes("alice") || s.Includes("bob") || s.Includes("") {
		t.Errorf("tenant scope = %+v", s)
	}
	if s := ListScope(Caller{}); s.All || len(s.UserIDs) != 0 || s.Includes("") {
		t.Errorf("no-identity scope = %+v", s)
	}
}

func TestFromClaims(t *testing.T) {
	if c := FromClaims(nil); c != (Caller{}) {
		t.Errorf("nil claims = %+v", c)
	}
	c := FromClaims(&auth.AccessClaims{UserID: "u", IsAdmin: true, ImpersonatedBy: "a", Source: auth.SourceUserAPIToken})
	if c.UserID != "u" || !c.IsAdmin || c.ImpersonatedBy != "a" || c.Source != auth.SourceUserAPIToken {
		t.Errorf("FromClaims = %+v", c)
	}
}
