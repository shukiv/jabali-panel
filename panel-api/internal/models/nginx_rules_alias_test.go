package models

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/nginxalias"
)

func TestPathUnder(t *testing.T) {
	for _, tc := range []struct {
		p, dir string
		want   bool
	}{
		{"/home/bob", "/home/bob/", true},
		{"/home/bob/files/", "/home/bob", true},
		{"/home/bob2/files", "/home/bob/", false},
		{"/home/bob/../alice", "/home/bob", false},
		{"/home/alice/../bob/site", "/home/./bob/", true},
		{"/home/bob", "/", true},
		{"/home/bob", "", false},
	} {
		require.Equal(t, tc.want, PathUnder(tc.p, tc.dir), "%q under %q", tc.p, tc.dir)
	}
}

func TestNginxRulesAliasHome(t *testing.T) {
	for _, tc := range []struct {
		target string
		keep   bool
	}{
		{"/home/bob", false},
		{"/home/bob/", true},
		{"/home/bob/site", true},
		{"/home/bob/x", true},
		{"/home/bob2/", false},
	} {
		rules := NginxRules{{Type: "static_alias", Target: tc.target}}
		kept, removed := rules.WithoutAliasesOutside("/home/bob/")
		if tc.keep {
			require.Equal(t, rules, kept, tc.target)
			require.Empty(t, removed, tc.target)
		} else {
			require.Empty(t, kept, tc.target)
			require.Equal(t, []int{0}, removed, tc.target)
		}
	}
}

func TestNginxRulesWithAliasesMoved(t *testing.T) {
	homes := NginxRules{
		{Type: "static_alias", Target: "/home/alice"},
		{Type: "static_alias", Target: "/home/alice/"},
		{Type: "media_alias", Target: "/home/alice/x"},
	}
	moved, dropped := homes.WithAliasesMoved("/home/alice", "/home/bob", "/home/bob/")
	require.Equal(t, NginxRules{{Type: "static_alias", Target: "/home/bob/"}, {Type: "media_alias", Target: "/home/bob/x"}}, moved)
	require.Equal(t, homes[:1], dropped)

	const from, to = "/home/alice/public_html", "/home/bob/public_html"
	for _, suffix := range []string{"", "/"} {
		for _, slash := range []string{"", "/"} {
			rules := NginxRules{
				{Type: "static_alias", Target: from + slash},
				{Type: "media_alias", Target: from + "_assets/"},
				{Type: "proxy_pass", Target: from + "/backend"},
				{Type: "media_alias", Target: from + "/uploads" + slash},
				{Type: "static_alias", Target: "/home/bob/other/"},
				{Type: "static_alias", Target: "/home/bob2/"},
			}
			kept, removed := rules.WithAliasesMoved(from+suffix, to+suffix, "/home/bob"+suffix)
			require.Equal(t, NginxRules{{Type: "static_alias", Target: to + slash}, rules[2], {Type: "media_alias", Target: to + "/uploads" + slash}, rules[4]}, kept)
			require.Equal(t, NginxRules{rules[1], rules[5]}, removed)
			require.Equal(t, from+slash, rules[0].Target)
			safe, idx := rules.WithoutAliasesOutside("/home/bob/")
			require.Equal(t, NginxRules{rules[2], rules[4]}, safe)
			require.Equal(t, []int{0, 1, 3, 5}, idx)
		}
	}
}

func TestNginxRulesSystemRestore(t *testing.T) {
	const raw = `[{"type":"static_alias","target":"/home/bob/assets/","path":"/files/"},{"type":"media_alias","target":"/home/bob2/media/"},{"type":"rewrite","pattern":"^/old$","replacement":"/new"}]`
	filtered, count, err := nginxalias.FilterRestoredRules(raw, "/home/bob/")
	require.NoError(t, err)
	require.Equal(t, 1, count)
	var rules NginxRules
	require.NoError(t, rules.Scan(raw))
	kept, _ := rules.WithoutAliasesOutside("/home/bob/")
	var restored NginxRules
	require.NoError(t, restored.Scan(filtered))
	require.Equal(t, kept, restored)
}
