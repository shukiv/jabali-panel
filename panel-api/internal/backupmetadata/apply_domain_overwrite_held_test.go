package backupmetadata

import (
	"context"
	"strings"
	"testing"
)

// An overwrite restore must not bring back online a domain that a containment
// or a suspension holds off; a normal domain still takes the bundle's flag.
func TestApply_OverwriteKeepsAHeldDomainDisabled(t *testing.T) {
	cases := []struct {
		name        string
		contain     bool
		suspended   bool
		wantEnabled bool
		wantLine    bool
	}{
		{"contain_disabled", true, false, false, true},
		{"account_suspended", false, true, false, true},
		{"normal domain takes the bundle's flag", false, false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := odSetup("d-own", true, "")
			held := odOwn("d-own")
			held.IsEnabled = !tc.contain && !tc.suspended
			held.ContainDisabled, held.AccountSuspended = tc.contain, tc.suspended
			f.domains.rows["d-own"] = held
			meta := odMeta("d-own")
			meta.Domains[0].IsEnabled = true

			r := Apply(context.Background(), meta, f.deps)

			got := f.own("d-own") // read back from the store
			if got.IsEnabled != tc.wantEnabled {
				t.Errorf("is_enabled = %v, want %v (errors %v)", got.IsEnabled, tc.wantEnabled, r.Errors)
			}
			found := false
			for _, e := range r.Errors {
				if strings.Contains(e, "stays disabled while the account is contained or suspended") {
					found = true
				}
			}
			if found != tc.wantLine {
				t.Errorf("report line present = %v, want %v: %v", found, tc.wantLine, r.Errors)
			}
		})
	}
}
