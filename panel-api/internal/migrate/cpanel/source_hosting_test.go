package cpanel

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Shuki 11-28: an import keeps the source's DNS and mail where they really
// are. Public NS not the source's (nor ours) → DNS hosted elsewhere; every MX
// away from the source server and this one → mail provider custom with the
// source mail records kept. Anything inconclusive imports as before.

const sourceIP = "192.0.2.10"

func hostingZone(mx string) string {
	return `$ORIGIN example.com.
$TTL 14400
@    IN SOA ns1.oldhost.net. admin.example.com. ( 1 3600 1800 1209600 86400 )
@    IN NS  ns1.oldhost.net.
@    IN NS  ns2.oldhost.net.
@    IN A   ` + sourceIP + `
mail IN A   ` + sourceIP + `
www  IN A   ` + sourceIP + `
@    IN MX  ` + mx + `
@    IN TXT "v=spf1 include:_spf.google.com ~all"
_dmarc IN TXT "v=DMARC1; p=none"
google._domainkey IN TXT "v=DKIM1; k=rsa; p=MIIB"
cpanel IN A ` + sourceIP + `
`
}

type answer struct {
	vals    []string
	queried bool
}

// stubDNS answers the public lookups; an unlisted name panics, so a test
// proves which lookups ran.
func stubDNS(t *testing.T, ns, mx, host map[string]answer) {
	t.Helper()
	pick := func(kind string, m map[string]answer) func(context.Context, string) ([]string, bool) {
		return func(_ context.Context, name string) ([]string, bool) {
			a, ok := m[name]
			if !ok {
				panic("unexpected " + kind + " lookup: " + name)
			}
			return a.vals, a.queried
		}
	}
	oldNS, oldMX, oldHost := lookupNS, lookupMX, lookupHost
	lookupNS, lookupMX, lookupHost = pick("NS", ns), pick("MX", mx), pick("host", host)
	t.Cleanup(func() { lookupNS, lookupMX, lookupHost = oldNS, oldMX, oldHost })
}

type cmdAgent struct{ cmds []string }

// mailRepo also takes the email-state write the Jabali-mail path makes.
type mailRepo struct{ recordingDomainRepo }

func (*mailRepo) UpdateEmailState(context.Context, string, repository.DomainEmailState) error {
	return nil
}

func (a *cmdAgent) Call(_ context.Context, command string, _ any) (json.RawMessage, error) {
	a.cmds = append(a.cmds, command)
	return json.RawMessage(`{"ok":true,"dkim_selector":"s","dkim_public_key":"k"}`), nil
}

// importOne runs ImportDomainsWith over one example.com zone, with a mailbox
// dir for it on the source, and returns its row, notes and agent commands.
func importOne(t *testing.T, zone string, hosting *SourceHosting) (*models.Domain, []string, []string) {
	t.Helper()
	dir := t.TempDir()
	zonePath := filepath.Join(dir, "example.com.db")
	if err := os.WriteFile(zonePath, []byte(zone), 0o644); err != nil {
		t.Fatal(err)
	}
	mailRoot := filepath.Join(dir, "mail")
	if err := os.MkdirAll(filepath.Join(mailRoot, "example.com", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := &mailRepo{}
	ag := &cmdAgent{}
	res, err := ImportDomainsWith(context.Background(), repo, ag,
		&ParsedTarball{ExtractDir: dir, ZoneFiles: []string{zonePath}, MailRoot: mailRoot},
		"01USERULID0000000000000000", "carol", hosting, testGuards())
	if err != nil {
		t.Fatal(err)
	}
	d := rowByName(repo.created, "example.com")
	if d == nil {
		t.Fatalf("example.com not created; notes %q", res.Skipped)
	}
	return d, res.Skipped, ag.cmds
}

func hasNote(notes []string, prefix string) bool {
	for _, n := range notes {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

var (
	cloudflareNS = answer{[]string{"kip.ns.cloudflare.com", "uma.ns.cloudflare.com"}, true}
	sourceNS     = answer{[]string{"ns1.oldhost.net", "ns2.oldhost.net"}, true}
	googleMX     = answer{[]string{"aspmx.l.google.com"}, true}
	googleIP     = answer{[]string{"142.250.1.27"}, true}
	noAnswer     = answer{nil, false}
)

func newHosting() *SourceHosting {
	return &SourceHosting{ImportsDNS: true, ServerNS: []string{"ns1.newbox.net", "ns2.newbox.net"}, ServerIPs: []string{"203.0.113.9"}}
}

func TestImport_DNSAndMailElsewhere(t *testing.T) {
	stubDNS(t,
		map[string]answer{"example.com": cloudflareNS},
		map[string]answer{"example.com": googleMX},
		map[string]answer{"aspmx.l.google.com": googleIP})

	// The source zone's own MX (the apex, on the source box) is stale: with DNS
	// at Cloudflare the public MX is what counts.
	d, notes, cmds := importOne(t, hostingZone("0 example.com."), newHosting())

	if !d.DNSDisabled || !hasNote(notes, "dns_hosted_elsewhere:example.com") {
		t.Errorf("DNSDisabled=%v notes=%q, want DNS hosted elsewhere", d.DNSDisabled, notes)
	}
	if d.MailProvider != models.MailProviderCustom || d.EmailEnabled || !d.SkipAutoSAN {
		t.Errorf("mail: provider=%q email=%v skipAutoSAN=%v, want custom/false/true", d.MailProvider, d.EmailEnabled, d.SkipAutoSAN)
	}
	if !hasNote(notes, "mail_hosted_elsewhere:example.com") {
		t.Errorf("notes %q lack the mail note", notes)
	}
	for _, c := range cmds {
		if c == "domain.email_enable" {
			t.Error("Jabali mail was enabled for a domain whose mail is elsewhere")
		}
	}
}

func TestImport_DNSHereExternalMXFromZone(t *testing.T) {
	stubDNS(t,
		map[string]answer{"example.com": sourceNS},
		nil, // DNS here: the zone's MX counts, no public MX lookup
		map[string]answer{"aspmx.l.google.com": googleIP})

	d, notes, _ := importOne(t, hostingZone("1 aspmx.l.google.com."), newHosting())

	if d.DNSDisabled {
		t.Errorf("DNS delegated to the source's nameservers must stay here; notes %q", notes)
	}
	if d.MailProvider != models.MailProviderCustom {
		t.Errorf("provider = %q, want custom", d.MailProvider)
	}
}

func TestImport_InZoneMXOffBox(t *testing.T) {
	stubDNS(t, map[string]answer{"example.com": sourceNS}, nil, nil)
	zone := hostingZone("10 mx") + "mx IN A 198.51.100.7\n" // relative target, another host

	d, _, _ := importOne(t, zone, newHosting())

	if d.MailProvider != models.MailProviderCustom {
		t.Errorf("provider = %q, want custom (mx.example.com is not the source box)", d.MailProvider)
	}
}

func TestImport_StaysHere(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mx      string
		hosting *SourceHosting
		ns      answer
		host    map[string]answer
	}{
		{"MX on the source box", "0 example.com.", newHosting(), sourceNS, nil},
		{"public NS are this server's", "0 example.com.", newHosting(),
			answer{[]string{"ns1.newbox.net", "ns2.newbox.net"}, true}, nil},
		{"NS lookup inconclusive", "0 example.com.", newHosting(), noAnswer, nil},
		{"MX target lookup inconclusive", "1 aspmx.l.google.com.", newHosting(), sourceNS,
			map[string]answer{"aspmx.l.google.com": noAnswer}},
		{"MX target already this server", "1 mx.newbox.net.", newHosting(), sourceNS,
			map[string]answer{"mx.newbox.net": {[]string{"203.0.113.9"}, true}}},
		{"plan does not import DNS", "1 aspmx.l.google.com.",
			&SourceHosting{ServerNS: []string{"ns1.newbox.net"}}, sourceNS, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubDNS(t, map[string]answer{"example.com": tc.ns}, nil, tc.host)

			d, notes, cmds := importOne(t, hostingZone(tc.mx), tc.hosting)

			if d.DNSDisabled || d.MailProvider == models.MailProviderCustom {
				t.Errorf("DNSDisabled=%v provider=%q notes=%q, want DNS and mail here", d.DNSDisabled, d.MailProvider, notes)
			}
			if !strings.Contains(strings.Join(cmds, " "), "domain.email_enable") {
				t.Error("a source mail domain kept here must get Jabali mail")
			}
		})
	}
}

func TestImport_NilHostingDoesNoLookups(t *testing.T) {
	stubDNS(t, nil, nil, nil) // any lookup panics

	d, _, _ := importOne(t, hostingZone("1 aspmx.l.google.com."), nil)

	if d.DNSDisabled || d.MailProvider == models.MailProviderCustom {
		t.Errorf("nil hosting changed the import: DNSDisabled=%v provider=%q", d.DNSDisabled, d.MailProvider)
	}
}

func TestImportDNS_SkipsZoneHostedElsewhere(t *testing.T) {
	parsed := writeZone(t, hostingZone("1 aspmx.l.google.com."))
	repo := domains("example.com")
	repo.byName["example.com"].DNSDisabled = true
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{}}
	recs := &fakeDNSRecordRepo{}

	res, err := ImportDNS(context.Background(), zones, recs, repo, testUser, parsed, "203.0.113.9", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs.created) != 0 || !hasNote(res.Skipped, "dns_skip:hosted_elsewhere:example.com") {
		t.Errorf("created %d records, notes %q; want none and the skip note", len(recs.created), res.Skipped)
	}
}

func TestImportDNS_CustomMailKeepsSourceMailRecords(t *testing.T) {
	parsed := writeZone(t, hostingZone("1 aspmx.l.google.com."))
	repo := domains("example.com")
	repo.byName["example.com"].MailProvider = models.MailProviderCustom
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"example.com": {ID: "z1", Name: "example.com"}}}
	recs := &fakeDNSRecordRepo{}

	if _, err := ImportDNS(context.Background(), zones, recs, repo, testUser, parsed, "203.0.113.9", 0); err != nil {
		t.Fatal(err)
	}
	got := createdNames(recs)
	for _, want := range []string{"@/MX", "@/TXT", "_dmarc/TXT", "google._domainkey/TXT"} {
		if !got[want] {
			t.Errorf("source mail record %s dropped; created %v", want, got)
		}
	}
	for _, gone := range []string{"@/NS", "@/A", "cpanel/A"} {
		if got[gone] {
			t.Errorf("%s imported; the apex and cPanel's own names stay filtered", gone)
		}
	}
	for _, r := range recs.created {
		if r.Type == "MX" && (r.Content != "aspmx.l.google.com" || r.Priority != 1) {
			t.Errorf("MX = %q prio %d, want aspmx.l.google.com prio 1", r.Content, r.Priority)
		}
	}
}

func TestImportDNS_JabaliMailStillDropsSourceMailRecords(t *testing.T) {
	parsed := writeZone(t, hostingZone("0 example.com."))
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"example.com": {ID: "z1", Name: "example.com"}}}
	recs := &fakeDNSRecordRepo{}

	if _, err := ImportDNS(context.Background(), zones, recs, domains("example.com"), testUser, parsed, "203.0.113.9", 0); err != nil {
		t.Fatal(err)
	}
	got := createdNames(recs)
	for _, gone := range []string{"@/MX", "_dmarc/TXT", "google._domainkey/TXT", "mail/A"} {
		if got[gone] {
			t.Errorf("%s imported for a Jabali-mail domain (#327 drops them)", gone)
		}
	}
}

func TestParseBINDZone_RelativeMXTarget(t *testing.T) {
	zone, _, ok := ParseBINDZone(strings.NewReader("$ORIGIN example.com.\n@ IN MX 10 mail\n@ IN MX 20 mx.other.net.\n"), "example.com")
	if !ok {
		t.Fatal("parse failed")
	}
	var got []string
	for _, r := range zone.Records {
		got = append(got, r.Content)
	}
	if strings.Join(got, ",") != "mail.example.com,mx.other.net" {
		t.Errorf("MX targets = %v, want [mail.example.com mx.other.net]", got)
	}
}
