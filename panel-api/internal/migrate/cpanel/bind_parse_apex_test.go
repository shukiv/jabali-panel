package cpanel

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// --- fake DNS repos (JAB-28: ImportDNS writes the panel dns_records table) ---

type fakeDNSZoneRepo struct{ byName map[string]*models.DNSZone }

func (f *fakeDNSZoneRepo) FindByName(_ context.Context, name string) (*models.DNSZone, error) {
	return f.byName[name], nil
}
func (f *fakeDNSZoneRepo) Create(context.Context, *models.DNSZone) error             { return nil }
func (f *fakeDNSZoneRepo) Update(context.Context, *models.DNSZone) error             { return nil }
func (f *fakeDNSZoneRepo) UpdateSerial(context.Context, string, int64) error         { return nil }
func (f *fakeDNSZoneRepo) Delete(context.Context, string) error                      { return nil }
func (f *fakeDNSZoneRepo) FindByID(context.Context, string) (*models.DNSZone, error) { return nil, nil }
func (f *fakeDNSZoneRepo) FindByDomainID(context.Context, string) (*models.DNSZone, error) {
	return nil, nil
}
func (f *fakeDNSZoneRepo) ListAll(context.Context) ([]models.DNSZone, error) { return nil, nil }
func (f *fakeDNSZoneRepo) SetPushResult(context.Context, string, *time.Time, string) error {
	return nil
}
func (f *fakeDNSZoneRepo) FindByDomainIDs(context.Context, []string) ([]models.DNSZone, error) {
	return nil, nil
}

type fakeDNSRecordRepo struct {
	existing []models.DNSRecord
	created  []models.DNSRecord
}

func (f *fakeDNSRecordRepo) ListByZoneID(context.Context, string) ([]models.DNSRecord, error) {
	return f.existing, nil
}
func (f *fakeDNSRecordRepo) Create(_ context.Context, r *models.DNSRecord) error {
	f.created = append(f.created, *r)
	return nil
}
func (f *fakeDNSRecordRepo) Update(context.Context, *models.DNSRecord) error { return nil }
func (f *fakeDNSRecordRepo) Delete(context.Context, string) error            { return nil }
func (f *fakeDNSRecordRepo) FindByID(context.Context, string) (*models.DNSRecord, error) {
	return nil, nil
}
func (f *fakeDNSRecordRepo) DeleteByZoneID(context.Context, string) error { return nil }
func (f *fakeDNSRecordRepo) CountByZoneIDs(context.Context, []string) (map[string]int64, error) {
	return map[string]int64{}, nil
}
func (f *fakeDNSRecordRepo) DeleteByZoneIDAndManagedBy(context.Context, string, string) error {
	return nil
}

var (
	_ repository.DNSZoneRepository   = (*fakeDNSZoneRepo)(nil)
	_ repository.DNSRecordRepository = (*fakeDNSRecordRepo)(nil)
)

// fakeDomainRepo embeds the interface (nil) and overrides only FindByName —
// the only method ImportDNS calls (JAB-28 find-or-create the zone).
type fakeDomainRepo struct {
	repository.DomainRepository
	byName map[string]*models.Domain
}

func (f *fakeDomainRepo) FindByName(_ context.Context, name string) (*models.Domain, error) {
	return f.byName[name], nil
}

const testUser = "user-target"

func domains(names ...string) *fakeDomainRepo {
	m := map[string]*models.Domain{}
	for _, n := range names {
		m[n] = &models.Domain{ID: "dom-" + n, Name: n, UserID: testUser}
	}
	return &fakeDomainRepo{byName: m}
}

func writeZone(t *testing.T, zone string) *ParsedTarball {
	t.Helper()
	dir := t.TempDir()
	// Name the file after its $ORIGIN, as cPanel does.
	name := "example.com"
	if f := strings.Fields(strings.TrimPrefix(zone, "$ORIGIN")); strings.HasPrefix(zone, "$ORIGIN") && len(f) > 0 {
		name = strings.TrimSuffix(f[0], ".")
	}
	zonePath := filepath.Join(dir, name+".db")
	if err := os.WriteFile(zonePath, []byte(zone), 0o644); err != nil {
		t.Fatal(err)
	}
	return &ParsedTarball{ZoneFiles: []string{zonePath}}
}

func createdNames(recs *fakeDNSRecordRepo) map[string]bool {
	out := map[string]bool{}
	for _, r := range recs.created {
		out[r.Name+"/"+r.Type] = true
	}
	return out
}

// Apex NS + apex A/AAAA are filtered once per zone; www A imports.
func TestImportDNS_ApexFilteredWwwImported(t *testing.T) {
	parsed := writeZone(t, `$ORIGIN example.com.
$TTL 14400
@   IN  SOA ns1.example.com. admin.example.com. ( 2026010101 3600 1800 1209600 86400 )
@       IN  NS  ns1.example.com.
@       IN  NS  ns2.example.com.
www     IN  A   192.0.2.10
@       IN  A   192.0.2.10
`)
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"example.com": {ID: "z1", Name: "example.com"}}}
	recs := &fakeDNSRecordRepo{}
	res, err := ImportDNS(context.Background(), zones, recs, domains("example.com"), testUser, parsed, "203.0.113.9", 0)
	if err != nil {
		t.Fatalf("ImportDNS: %v", err)
	}
	n := 0
	for _, s := range res.Skipped {
		if strings.HasPrefix(s, "apex_ns_a_handled_by_jabali:") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("apex skip note emitted %d times, want 1 (skipped=%v)", n, res.Skipped)
	}
	got := createdNames(recs)
	if !got["www/A"] {
		t.Errorf("www A should be imported, created=%v", recs.created)
	}
	if got["@/A"] {
		t.Errorf("apex A must NOT be imported (jabali owns the apex)")
	}
}

func TestImportDNS_ServiceHostnames(t *testing.T) {
	const zone = `$ORIGIN shop.test.
@     IN A 192.0.2.10
www   IN A 192.0.2.10
admin IN A 192.0.2.10
blog  IN A 192.0.2.10
`
	for _, tc := range []struct {
		name             string
		serviceHostnames []string
		domainNames      []string
		wantAdmin        bool
	}{
		{"Virtualmin service", []string{"admin"}, []string{"shop.test"}, false},
		{"cPanel subdomain", nil, []string{"shop.test"}, true},
		{"imported domain", []string{"admin"}, []string{"shop.test", "Admin.Shop.Test"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed := writeZone(t, zone)
			parsed.ServiceHostnames = tc.serviceHostnames
			parsed.DomainNames = tc.domainNames
			zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"shop.test": {ID: "z1", Name: "shop.test"}}}
			recs := &fakeDNSRecordRepo{}
			res, err := ImportDNS(context.Background(), zones, recs, domains(tc.domainNames...), testUser, parsed, "203.0.113.9", 0)
			if err != nil {
				t.Fatalf("ImportDNS: %v", err)
			}
			got := createdNames(recs)
			if got["@/A"] || !got["www/A"] || !got["blog/A"] || got["admin/A"] != tc.wantAdmin {
				t.Errorf("want www and blog, admin=%t, no apex, got %v", tc.wantAdmin, got)
			}
			if dropped := slices.Contains(res.Skipped, "cpanel_service_subdomains_dropped:shop.test"); dropped != !tc.wantAdmin {
				t.Errorf("unexpected service skip notes: %v", res.Skipped)
			}
		})
	}
}

// Custom/subdomain records import; a source record whose (name,type) collides
// with a jabali bootstrap record (apex MX) is skipped so mail stays on jabali.
func TestImportDNS_ImportsCustomDedupsBootstrap(t *testing.T) {
	parsed := writeZone(t, `$ORIGIN example.com.
$TTL 14400
@   IN  SOA ns1.example.com. admin.example.com. ( 1 3600 1800 1209600 86400 )
@              IN  MX  10 mail.source.example.
digibandit     IN  A   209.166.145.172
pizza          IN  A   209.166.145.175
mail._domainkey IN TXT "v=DKIM1; k=rsa; p=abc"
`)
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"example.com": {ID: "z1", Name: "example.com"}}}
	recs := &fakeDNSRecordRepo{existing: []models.DNSRecord{{Name: "@", Type: "MX", Content: "10 mail.example.com"}}}
	if _, err := ImportDNS(context.Background(), zones, recs, domains("example.com"), testUser, parsed, "203.0.113.9", 0); err != nil {
		t.Fatalf("ImportDNS: %v", err)
	}
	got := createdNames(recs)
	for _, want := range []string{"digibandit/A", "pizza/A"} {
		if !got[want] {
			t.Errorf("expected %s imported; created=%v", want, recs.created)
		}
	}
	if got["@/MX"] {
		t.Errorf("source apex MX must be skipped (jabali bootstrap MX wins)")
	}
	// #327: source mail-infrastructure records (DKIM here) are NOT imported —
	// jabali regenerates DKIM/SPF/DMARC for THIS server, so importing the
	// source's would duplicate them and pin the old server's selector/IP.
	if got["mail._domainkey/TXT"] {
		t.Errorf("source DKIM must be dropped as mail-infra (jabali owns DKIM)")
	}
}

// zone_not_provisioned when the domain's zone doesn't exist yet.
func TestImportDNS_SkipsWhenZoneMissing(t *testing.T) {
	parsed := writeZone(t, `$ORIGIN example.com.
www IN A 192.0.2.1
`)
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{}}
	recs := &fakeDNSRecordRepo{}
	// Neither the zone nor the domain exist -> domain_not_found, nothing created.
	res, _ := ImportDNS(context.Background(), zones, recs, &fakeDomainRepo{byName: map[string]*models.Domain{}}, testUser, parsed, "203.0.113.9", 0)
	if len(recs.created) != 0 {
		t.Errorf("no records should be created when the domain is missing")
	}
	found := false
	for _, s := range res.Skipped {
		if strings.HasPrefix(s, "domain_not_found:") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected domain_not_found skip, got %v", res.Skipped)
	}

	// Zone missing but the domain EXISTS -> the zone is created + records land.
	recs2 := &fakeDNSRecordRepo{}
	res2, _ := ImportDNS(context.Background(), &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{}}, recs2, domains("example.com"), testUser, writeZone(t, "$ORIGIN example.com.\nwww IN A 192.0.2.1\n"), "203.0.113.9", 0)
	if !createdNames(recs2)["www/A"] {
		t.Errorf("zone should be auto-created and www A imported; created=%v skipped=%v", recs2.created, res2.Skipped)
	}
}

// A zone file whose $ORIGIN names another domain writes nothing to it.
func TestImportDNS_RefusesOriginMismatch(t *testing.T) {
	dir := t.TempDir()
	zonePath := filepath.Join(dir, "a.example.db")
	if err := os.WriteFile(zonePath, []byte("$ORIGIN b.example.\nwww IN A 192.0.2.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"b.example": {ID: "zb", Name: "b.example"}}}
	recs := &fakeDNSRecordRepo{}
	res, err := ImportDNS(context.Background(), zones, recs, domains("a.example", "b.example"), testUser, &ParsedTarball{ZoneFiles: []string{zonePath}}, "203.0.113.9", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs.created) != 0 || !hasNote(res.Skipped, "dns_skip:origin_mismatch:b.example") {
		t.Errorf("created %d records, notes %q; want none and the origin_mismatch note", len(recs.created), res.Skipped)
	}
}

// A zone for a domain owned by another user writes nothing.
func TestImportDNS_RefusesForeignDomain(t *testing.T) {
	repo := domains("example.com")
	repo.byName["example.com"].UserID = "someone-else"
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"example.com": {ID: "z1", Name: "example.com"}}}
	recs := &fakeDNSRecordRepo{}
	res, err := ImportDNS(context.Background(), zones, recs, repo, testUser, writeZone(t, "$ORIGIN example.com.\nwww IN A 192.0.2.1\n"), "203.0.113.9", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs.created) != 0 || !hasNote(res.Skipped, "dns_skip:not_owner:example.com") {
		t.Errorf("created %d records, notes %q; want none and the not_owner note", len(recs.created), res.Skipped)
	}
}

func TestToPanelRecordName(t *testing.T) {
	cases := []struct{ name, origin, want string }{
		{"itflow.app", "itflow.app", "@"},
		{"itflow.app.", "itflow.app", "@"},
		{"@", "itflow.app", "@"},
		{"digibandit.itflow.app", "itflow.app", "digibandit"},
		{"mail._domainkey.itflow.app", "itflow.app", "mail._domainkey"},
		{"www", "itflow.app", "www"},
	}
	for _, c := range cases {
		if got := toPanelRecordName(c.name, c.origin); got != c.want {
			t.Errorf("toPanelRecordName(%q,%q) = %q, want %q", c.name, c.origin, got, c.want)
		}
	}
}

// JAB-28: SRV priority must go in the DNSRecord.Prio column, with content =
// "weight port target" only — else PowerDNS serves a malformed SRV that doesn't
// resolve (QA: _submission._tcp.itflow.app existed but didn't answer).
func TestParseBINDZone_SRVPriorityColumn(t *testing.T) {
	zone := "$ORIGIN example.com.\n_submission._tcp  IN  SRV  1 0 587 mail.example.com.\n"
	z, _, ok := ParseBINDZone(strings.NewReader(zone), "example.com")
	if !ok {
		t.Fatal("ParseBINDZone failed")
	}
	var srv *migrate.DNSRecord
	for i := range z.Records {
		if z.Records[i].Type == "SRV" {
			srv = &z.Records[i]
			break
		}
	}
	if srv == nil {
		t.Fatal("no SRV record parsed")
	}
	if srv.Prio != 1 {
		t.Errorf("SRV Prio = %d, want 1 (priority in the prio column)", srv.Prio)
	}
	if srv.Content != "0 587 mail.example.com" {
		t.Errorf("SRV Content = %q, want \"0 587 mail.example.com\" (weight port target, no priority)", srv.Content)
	}
}

// GH #327: CAA records must import (PowerDNS + the panel API both support them),
// not be dropped as unsupported.
func TestParseBINDZone_CAA(t *testing.T) {
	zone := "$ORIGIN example.com.\n@  IN  CAA  0 issue \"letsencrypt.org\"\n"
	z, _, ok := ParseBINDZone(strings.NewReader(zone), "example.com")
	if !ok {
		t.Fatal("ParseBINDZone failed")
	}
	var caa *migrate.DNSRecord
	for i := range z.Records {
		if z.Records[i].Type == "CAA" {
			caa = &z.Records[i]
			break
		}
	}
	if caa == nil {
		t.Fatal("CAA record dropped on import")
	}
	if caa.Content != "0 issue \"letsencrypt.org\"" {
		t.Errorf("CAA content = %q, want verbatim rdata", caa.Content)
	}
}

// GH #527: migrated records adopt the panel's default TTL instead of the
// source zone's, so a migrated zone isn't a mix of source TTLs.
func TestImportDNS_NormalizesTTLToDefault(t *testing.T) {
	parsed := writeZone(t, `$ORIGIN example.com.
$TTL 14400
@   IN  SOA ns1.example.com. admin.example.com. ( 1 3600 1800 1209600 86400 )
www     IN  A   192.0.2.10
shop    IN  A   192.0.2.11
`)
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"example.com": {ID: "z1", Name: "example.com"}}}
	recs := &fakeDNSRecordRepo{}
	if _, err := ImportDNS(context.Background(), zones, recs, domains("example.com"), testUser, parsed, "203.0.113.9", 300); err != nil {
		t.Fatalf("ImportDNS: %v", err)
	}
	if len(recs.created) == 0 {
		t.Fatal("no records imported")
	}
	for _, r := range recs.created {
		if r.TTL != 300 {
			t.Errorf("%s/%s TTL = %d, want 300 (normalized from source 14400)", r.Name, r.Type, r.TTL)
		}
	}
}

func TestTTLOrDefault(t *testing.T) {
	if got := ttlOrDefault(14400, 300); got != 300 {
		t.Errorf("ttlOrDefault(14400,300) = %d, want 300", got)
	}
	if got := ttlOrDefault(14400, 0); got != 14400 {
		t.Errorf("ttlOrDefault(14400,0) = %d, want 14400 (no default keeps source)", got)
	}
}

func (r *fakeDomainRepo) RewriteDocRootPrefix(context.Context, string, string, string) (int64, error) {
	return 0, nil
}
func (*fakeDomainRepo) SetReverseProxyPort(context.Context, string, int) error { return nil }
func (r *fakeDomainRepo) RewriteAliasPrefix(context.Context, string, string, string) (int64, error) {
	return 0, nil
}
func (r *fakeDomainRepo) TransferOwner(context.Context, string, string, string, repository.AliasMove) (models.NginxRules, error) {
	return nil, nil
}

// ListByZoneIDs added for the JAB-374 batch interface method.
func (m *fakeDNSRecordRepo) ListByZoneIDs(context.Context, []string) ([]models.DNSRecord, error) {
	return nil, nil
}

// Records written under an earlier $ORIGIN are not imported into the zone.
func TestImportDNS_DropsRecordsFromEarlierOrigin(t *testing.T) {
	dir := t.TempDir()
	zonePath := filepath.Join(dir, "a.example.db")
	body := "$ORIGIN victim.example.\nx IN A 192.0.2.1\n$ORIGIN a.example.\nwww IN A 192.0.2.2\n"
	if err := os.WriteFile(zonePath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"a.example": {ID: "za", Name: "a.example"}}}
	recs := &fakeDNSRecordRepo{}
	res, err := ImportDNS(context.Background(), zones, recs, domains("a.example"), testUser, &ParsedTarball{ZoneFiles: []string{zonePath}}, "203.0.113.9", 0)
	if err != nil {
		t.Fatal(err)
	}
	got := createdNames(recs)
	if len(recs.created) != 1 || !got["www/A"] || !hasNote(res.Skipped, "dns_skip:out_of_zone:a.example") {
		t.Errorf("created=%v notes=%q; want only www and the out_of_zone note", recs.created, res.Skipped)
	}
}

// An absolute owner outside the zone is not imported; in-zone records are.
func TestImportDNS_DropsAbsoluteOwnerOutsideZone(t *testing.T) {
	dir := t.TempDir()
	zonePath := filepath.Join(dir, "a.example.db")
	body := "$ORIGIN a.example.\ny.victim.example. IN A 192.0.2.1\nwww IN A 192.0.2.2\n"
	if err := os.WriteFile(zonePath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	zones := &fakeDNSZoneRepo{byName: map[string]*models.DNSZone{"a.example": {ID: "za", Name: "a.example"}}}
	recs := &fakeDNSRecordRepo{}
	res, err := ImportDNS(context.Background(), zones, recs, domains("a.example"), testUser, &ParsedTarball{ZoneFiles: []string{zonePath}}, "203.0.113.9", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs.created) != 1 || !createdNames(recs)["www/A"] || !hasNote(res.Skipped, "dns_skip:out_of_zone:a.example") {
		t.Errorf("created=%v notes=%q; want only www and the out_of_zone note", recs.created, res.Skipped)
	}
}

func (f *fakeDNSZoneRepo) SetPublishedIn(context.Context, string, *string) error { return nil }
