package main

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
)

func TestHomeSplitNeedsLegacyFallback(t *testing.T) {
	tests := []struct {
		name string
		res  *cpanel.HomeSplitResult
		want bool
	}{
		{name: "no userdata", res: &cpanel.HomeSplitResult{Skipped: []string{"home_split_skip:no_userdata_yaml — using legacy full-homedir rsync"}}, want: true},
		{name: "domains missing", res: &cpanel.HomeSplitResult{Skipped: []string{"home_split_skip:x src /archive/public_html missing"}}},
		{name: "no home directory", res: &cpanel.HomeSplitResult{Skipped: []string{"home_split_skip:no_homedir"}}},
		{name: "normal split", res: &cpanel.HomeSplitResult{DomainsCopied: 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := homeSplitNeedsLegacyFallback(tt.res); got != tt.want {
				t.Errorf("homeSplitNeedsLegacyFallback() = %t, want %t", got, tt.want)
			}
		})
	}
}
