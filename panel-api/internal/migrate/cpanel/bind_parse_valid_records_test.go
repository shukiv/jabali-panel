package cpanel

import (
	"strings"
	"testing"
)

// Valid zone-file lines whose value or whole record used to get lost.
func TestParseBINDZone_ValidRecordsKept(t *testing.T) {
	for _, tc := range []struct {
		name, line        string
		owner, typ, rdata string
		ttl               int
	}{
		{"parentheses in a quoted TXT", `note 300 IN TXT "call (office) first"`, "note.example.com", "TXT", "call (office) first", 300},
		{"double space in a quoted TXT", `note 300 IN TXT "a  b"`, "note.example.com", "TXT", "a  b", 300},
		{"escaped semicolon", `_dmarc 300 IN TXT "v=DMARC1\; p=none"`, "_dmarc.example.com", "TXT", "v=DMARC1; p=none", 300},
		{"escaped quote", `note 300 IN TXT "say \"hi\"; bye"`, "note.example.com", "TXT", `"say \"hi\"; bye"`, 300},
		{"decimal escape", `note 300 IN TXT "caf\195\169"`, "note.example.com", "TXT", "café", 300},
		{"split TXT", `k 300 IN TXT "abc" "def"`, "k.example.com", "TXT", "abcdef", 300},
		{"class before TTL", `www IN 300 A 192.0.2.1`, "www.example.com", "A", "192.0.2.1", 300},
		{"TTL with a unit", `www 1h IN A 192.0.2.1`, "www.example.com", "A", "192.0.2.1", 3600},
		{"TTL with two units", `www 1h30m A 192.0.2.1`, "www.example.com", "A", "192.0.2.1", 5400},
		{"no TTL and no class, inherited owner", "www 300 IN A 192.0.2.1\n\tAAAA 2001:db8::1", "www.example.com", "AAAA", "2001:db8::1", 14400},
		{"host named like a TTL", `1h IN A 192.0.2.1`, "1h.example.com", "A", "192.0.2.1", 14400},
		{"unbalanced parenthesis in a comment", "www 300 IN A 192.0.2.9 ; old (see note\nftp2 300 IN A 192.0.2.1", "ftp2.example.com", "A", "192.0.2.1", 300},
		{"comment inside parentheses", "k 300 IN TXT ( \"abc\" ; first\n \"def\" )", "k.example.com", "TXT", "abcdef", 300},
		{"null MX", `@ 300 IN MX 0 .`, "example.com", "MX", ".", 300},
		{"SRV for no service", `_pop3._tcp 300 IN SRV 0 0 0 .`, "_pop3._tcp.example.com", "SRV", "0 0 .", 300},
		{"relative SRV target", `_sip._tcp 300 IN SRV 5 10 5060 sip`, "_sip._tcp.example.com", "SRV", "10 5060 sip.example.com", 300},
		{"relative CNAME target", `blog 300 IN CNAME www`, "blog.example.com", "CNAME", "www.example.com", 300},
		{"CNAME to the apex", `blog 300 IN CNAME @`, "blog.example.com", "CNAME", "example.com", 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zone, skipped, ok := ParseBINDZone(strings.NewReader("$TTL 14400\n"+tc.line+"\n"), "example.com")
			if !ok || len(zone.Records) == 0 {
				t.Fatalf("no record: ok=%v skipped=%q", ok, skipped)
			}
			r := zone.Records[len(zone.Records)-1]
			if r.Name != tc.owner || r.Type != tc.typ || r.Content != tc.rdata || r.TTL != tc.ttl {
				t.Errorf("got %s %d %s %q, want %s %d %s %q (skipped %q)", r.Name, r.TTL, r.Type, r.Content, tc.owner, tc.ttl, tc.typ, tc.rdata, skipped)
			}
		})
	}
}
