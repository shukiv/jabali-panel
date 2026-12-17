package main

import (
	"strings"
	"testing"
)

func TestUserTokenScopesSelection(t *testing.T) {
	cases := []struct {
		name    string
		scopes  []string
		full    bool
		want    []string
		wantErr string
	}{
		{name: "neither", wantErr: "choose --full for a full-access token, or one or more --scope"},
		{name: "both", scopes: []string{"read:domains"}, full: true, wantErr: "choose either --full or --scope, not both"},
		{name: "full", full: true, want: []string{}},
		{name: "scoped", scopes: []string{"read:domains"}, want: []string{"read:domains"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := userTokenScopes(tc.scopes, tc.full)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("scopes = %#v, want %#v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("scopes = %#v, want %#v", got, tc.want)
				}
			}
		})
	}
}
