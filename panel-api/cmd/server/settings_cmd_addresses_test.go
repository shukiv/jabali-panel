package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/settingsops"
)

// The address and nameserver keys store what the REST PATCH stores (trimmed)
// and go through the same settingsops.Validate.
func TestSettingsAddressKeys(t *testing.T) {
	s := &models.ServerSettings{SSHPort: 22}
	for k, v := range map[string]string{
		"public_ipv4": " 203.0.113.9 ", "public_ipv6": "2001:db8::9",
		"ns1_name": "ns1.example.com", "ns1_ipv4": "203.0.113.9",
		"ns2_name": "ns2.example.com", "ns2_ipv4": "198.51.100.9",
	} {
		require.NoError(t, settableKeys[k].apply(s, v), k)
	}
	require.Equal(t, "203.0.113.9", s.PublicIPv4)
	require.Equal(t, "ns2.example.com", s.NS2Name)
	require.NoError(t, settingsops.Validate(s))

	for k, v := range map[string]string{
		"public_ipv4": "2001:db8::9", "public_ipv6": "203.0.113.9", "ns1_ipv4": "not-an-ip", "ns2_name": "bad name!",
	} {
		bad := *s
		require.NoError(t, settableKeys[k].apply(&bad, v))
		require.Error(t, settingsops.Validate(&bad), "%s=%s passed validation", k, v)
	}
}

// A new nameserver address rebinds PowerDNS, with the REST PATCH's call.
func TestApplySideEffects_NameserverAddressRebindsPowerDNS(t *testing.T) {
	before := models.ServerSettings{ID: 1, SSHPort: 22, NS1IPv4: "203.0.113.5", NS2IPv4: "203.0.113.5"}
	s := before
	s.NS1IPv4, s.NS2IPv4 = "203.0.113.9", "203.0.113.9"

	calls := stubSettingsDispatch(t, nil)
	require.NoError(t, applySettingsSideEffects(context.Background(), applyCmd(), nil, &s, before))
	require.Equal(t, []settingsops.AgentCall{
		{Method: "dns.pdns_rebind", Params: map[string]any{"addresses": []string{"203.0.113.9"}}, Timeout: 60 * time.Second},
	}, *calls)

	// Names only: no rebind.
	s = before
	s.NS1Name = "ns1.example.org"
	calls = stubSettingsDispatch(t, nil)
	require.NoError(t, applySettingsSideEffects(context.Background(), applyCmd(), nil, &s, before))
	require.Empty(t, *calls)
}

func TestAddressChangeNotes(t *testing.T) {
	orig := lookupDefaultIP
	t.Cleanup(func() { lookupDefaultIP = orig })
	pool := map[string]string{"ipv4": "203.0.113.5", "ipv6": "2001:db8::5"}
	lookupDefaultIP = func(_ context.Context, family string) string { return pool[family] }

	before := models.ServerSettings{PublicIPv4: "203.0.113.5", PublicIPv6: "2001:db8::5", NS1IPv4: "203.0.113.5", NS2IPv4: "198.51.100.2"}

	require.Empty(t, addressChangeNotes(context.Background(), before, before), "no change, no notes")

	// Settings moved before the pool, and ns1 left behind.
	after := before
	after.PublicIPv4 = "203.0.113.9"
	notes := strings.Join(addressChangeNotes(context.Background(), before, after), "\n")
	require.Contains(t, notes, "next reconcile pass")
	require.Contains(t, notes, "the IP pool's default ipv4 is still 203.0.113.5")
	require.Contains(t, notes, "jabali settings set ns1_ipv4=203.0.113.9")
	require.NotContains(t, notes, "ns2_ipv4", "ns2 is on another address")
	require.NotContains(t, notes, "ipv6")

	// The pool was moved first, and the nameserver too: nothing left to do.
	pool["ipv4"] = "203.0.113.9"
	after.NS1IPv4 = "203.0.113.9"
	require.Equal(t, []string{"DNS zones pick up the new addresses and nameserver names on the panel's next reconcile pass (about a minute)."},
		addressChangeNotes(context.Background(), before, after))

	// IPv6 compared as an address, not as text.
	after = before
	after.PublicIPv6 = "2001:DB8:0::5"
	for _, n := range addressChangeNotes(context.Background(), before, after) {
		require.NotContains(t, n, "Warning", "the same IPv6 written differently")
	}
}
