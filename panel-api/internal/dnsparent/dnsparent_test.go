package dnsparent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnscompile"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// world is an in-memory set of domains, zones and records.
type world struct {
	domains map[string]*models.Domain  // by name
	zones   map[string]*models.DNSZone // by domain id
	records map[string][]models.DNSRecord
	def     bool
	err     error // returned by every read when set
}

func newWorld() *world {
	return &world{domains: map[string]*models.Domain{}, zones: map[string]*models.DNSZone{}, records: map[string][]models.DNSRecord{}}
}

// add registers a verified, DNS-enabled domain owned by user with a zone.
func (w *world) add(name, user string) *models.Domain {
	d := &models.Domain{ID: "d-" + name, Name: name, UserID: user}
	d.OwnershipStatus = models.OwnershipVerified
	w.domains[name] = d
	w.zones[d.ID] = &models.DNSZone{ID: "z-" + name, DomainID: d.ID, Name: name, IsEnabled: true}
	return d
}

func (w *world) deps() Deps {
	return Deps{
		Domains:         (*wDomains)(w),
		Zones:           (*wZones)(w),
		Records:         (*wRecords)(w),
		Children:        (*wChildren)(w),
		DefaultInParent: func(context.Context) (bool, error) { return w.def, w.err },
	}
}

type wDomains world

// wChildren lists the strict subdomains of a name.
type wChildren world

func (w *wChildren) FindStrictSubdomains(_ context.Context, name string) ([]models.Domain, error) {
	var out []models.Domain
	for _, d := range w.domains {
		if strings.HasSuffix(d.Name, "."+name) {
			out = append(out, *d)
		}
	}
	return out, nil
}

func (w *wDomains) FindByID(_ context.Context, id string) (*models.Domain, error) {
	for _, d := range w.domains {
		if d.ID == id {
			return d, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (w *wDomains) FindByName(_ context.Context, name string) (*models.Domain, error) {
	if w.err != nil {
		return nil, w.err
	}
	if d, ok := w.domains[name]; ok {
		return d, nil
	}
	return nil, repository.ErrNotFound
}

type wZones world

func (w *wZones) FindByID(_ context.Context, id string) (*models.DNSZone, error) {
	if w.err != nil {
		return nil, w.err
	}
	for _, z := range w.zones {
		if z.ID == id {
			return z, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (w *wZones) FindByDomainID(_ context.Context, id string) (*models.DNSZone, error) {
	if w.err != nil {
		return nil, w.err
	}
	if z, ok := w.zones[id]; ok {
		return z, nil
	}
	return nil, repository.ErrNotFound
}

type wRecords world

func (w *wRecords) ListByZoneID(_ context.Context, id string) ([]models.DNSRecord, error) {
	return w.records[id], w.err
}

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

func TestDecide(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(w *world) *models.Domain
		status string
		reason string
		target string
	}{
		{"same owner merges", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusMerged, "", "example.com"},
		{"other owner never merges", func(w *world) *models.Domain {
			w.add("example.com", "u2")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonParentNotEligible, ""},
		{"delegation allowed on the parent does not cross accounts", func(w *world) *models.Domain {
			p := w.add("example.com", "u2")
			p.AllowSubdomainDelegation = true
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonParentNotEligible, ""},
		{"no hosted ancestor", func(w *world) *models.Domain {
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonNoParent, ""},
		{"parent DNS disabled", func(w *world) *models.Domain {
			p := w.add("example.com", "u1")
			p.DNSDisabled = true
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonParentDNSOff, ""},
		{"parent has no zone", func(w *world) *models.Domain {
			p := w.add("example.com", "u1")
			delete(w.zones, p.ID)
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonParentDNSOff, ""},
		{"parent zone disabled", func(w *world) *models.Domain {
			p := w.add("example.com", "u1")
			w.zones[p.ID].IsEnabled = false
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonParentDNSOff, ""},
		{"parent pending", func(w *world) *models.Domain {
			p := w.add("example.com", "u1")
			p.OwnershipStatus = models.OwnershipPending
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonParentPending, ""},
		{"child pending", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.OwnershipStatus = models.OwnershipPending
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonChildPending, ""},
		{"child DNS disabled", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSDisabled = true
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonChildDNSOff, ""},
		{"child DNSSEC on", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSSECEnabled = true
			c.DNSInParentZone = yes()
			return c
		}, StatusOwnZone, ReasonDNSSECOn, ""},
		{"unmanaged NS at the child apex", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			w.records["z-blog.example.com"] = []models.DNSRecord{{Name: "@", Type: "NS", Content: "ns.elsewhere.example"}}
			return c
		}, StatusOwnZone, ReasonDelegated, ""},
		{"managed NS at the child apex is not a delegation", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			w.records["z-blog.example.com"] = []models.DNSRecord{{Name: "@", Type: "NS", Content: "ns1.example.net", Managed: true}}
			return c
		}, StatusMerged, "", "example.com"},
		{"parent record at the child name", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			w.records["z-example.com"] = []models.DNSRecord{{Name: "blog", Type: "A", Content: "192.0.2.1", IsEnabled: true}}
			return c
		}, StatusOwnZone, ReasonNameConflict, ""},
		{"parent record below the child name", func(w *world) *models.Domain {
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			w.records["z-example.com"] = []models.DNSRecord{{Name: "www.blog", Type: "A", Content: "192.0.2.1", IsEnabled: true}}
			return c
		}, StatusOwnZone, ReasonNameConflict, ""},
		{"Default follows server setting on", func(w *world) *models.Domain {
			w.def = true
			w.add("example.com", "u1")
			return w.add("blog.example.com", "u1")
		}, StatusMerged, "", "example.com"},
		{"Default follows server setting off", func(w *world) *models.Domain {
			w.def = false
			w.add("example.com", "u1")
			return w.add("blog.example.com", "u1")
		}, StatusOwnZone, ReasonOff, ""},
		{"explicit No beats server Yes", func(w *world) *models.Domain {
			w.def = true
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = no()
			return c
		}, StatusOwnZone, ReasonOff, ""},
		{"explicit Yes beats server No", func(w *world) *models.Domain {
			w.def = false
			w.add("example.com", "u1")
			c := w.add("blog.example.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusMerged, "", "example.com"},
		{"nested: b merged, c targets a", func(w *world) *models.Domain {
			w.add("a.com", "u1")
			b := w.add("b.a.com", "u1")
			b.DNSInParentZone = yes()
			c := w.add("c.b.a.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusMerged, "", "a.com"},
		{"nested: b not merged, c targets b", func(w *world) *models.Domain {
			w.add("a.com", "u1")
			b := w.add("b.a.com", "u1")
			b.DNSInParentZone = no()
			c := w.add("c.b.a.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusMerged, "", "b.a.com"},
		{"nested: nearest hosted ancestor decides even if a higher one is another account's", func(w *world) *models.Domain {
			w.add("a.com", "u2")
			w.add("b.a.com", "u1")
			c := w.add("c.b.a.com", "u1")
			c.DNSInParentZone = yes()
			return c
		}, StatusMerged, "", "b.a.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			child := tc.setup(w)
			got, err := Decide(context.Background(), w.deps(), child)
			if err != nil {
				t.Fatalf("Decide: %v", err)
			}
			if got.Status != tc.status || got.Reason != tc.reason {
				t.Fatalf("got status=%q reason=%q, want status=%q reason=%q", got.Status, got.Reason, tc.status, tc.reason)
			}
			if tc.target != "" {
				if got.TargetZone == nil || got.TargetZone.Name != tc.target || got.TargetDomain == nil || got.TargetDomain.Name != tc.target {
					t.Fatalf("target = %+v, want %s", got.TargetZone, tc.target)
				}
			} else if got.TargetZone != nil || got.TargetDomain != nil {
				t.Fatalf("own_zone must carry no target, got %+v", got.TargetZone)
			}
		})
	}
}

func TestDecide_RepoErrorIsReturned(t *testing.T) {
	w := newWorld()
	w.add("example.com", "u1")
	c := w.add("blog.example.com", "u1")
	c.DNSInParentZone = yes()
	w.err = errors.New("db down")
	if _, err := Decide(context.Background(), w.deps(), c); err == nil {
		t.Fatal("repository error must be returned")
	}
	// A failing server-default read counts too.
	c.DNSInParentZone = nil
	if _, err := Decide(context.Background(), w.deps(), c); err == nil {
		t.Fatal("server default error must be returned")
	}
}

func mergedNames(m []Merged) []string {
	var out []string
	for _, x := range m {
		out = append(out, x.Domain.Name)
	}
	return out
}

func TestMergeChildren_IncludesDecisionAndKeptChildren(t *testing.T) {
	w := newWorld()
	w.add("example.com", "u1")
	a := w.add("a.example.com", "u1")
	a.DNSInParentZone = yes()
	// b is no longer wanted but still recorded in the parent: kept until its own zone is back.
	b := w.add("b.example.com", "u1")
	b.DNSInParentZone = no()
	pid := "z-example.com"
	w.zones[b.ID].PublishedInZoneID = &pid
	// c is on its own.
	w.add("c.example.com", "u1").DNSInParentZone = no()

	_, got, err := MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := mergedNames(got)
	if len(names) != 2 || names[0] != "a.example.com" || names[1] != "b.example.com" {
		t.Fatalf("merged = %v", names)
	}
	if !got[0].ViaDecision || got[1].ViaDecision {
		t.Fatalf("ViaDecision = %v, %v", got[0].ViaDecision, got[1].ViaDecision)
	}

	// A gated child drops out even while recorded in the parent.
	b.DNSDisabled = true
	_, got, _ = MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], nil, nil)
	if names := mergedNames(got); len(names) != 1 || names[0] != "a.example.com" {
		t.Fatalf("gated child kept: %v", names)
	}
}

// After an owner change, a child recorded in the parent's zone leaves it at
// once, so the new owner's records never ride in another account's zone.
func TestMergeChildren_OwnerChangeDropsRecordedChild(t *testing.T) {
	w := newWorld()
	w.add("example.com", "u1")
	c := w.add("blog.example.com", "u1")
	c.DNSInParentZone = yes()
	pid := "z-example.com"
	w.zones[c.ID].PublishedInZoneID = &pid
	w.records[w.zones[c.ID].ID] = []models.DNSRecord{{Name: "@", Type: "A", Content: "192.0.2.9", IsEnabled: true}}

	_, got, err := MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], nil, nil)
	if err != nil || len(got) != 1 {
		t.Fatalf("before the owner change: %v %v", got, err)
	}

	c.UserID = "u2" // moved to another account
	_, got, err = MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], nil, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("after the owner change the child must be gone from the parent's push: %v %v", got, err)
	}
	// ... and its own decision says why it keeps its own zone.
	dec, err := Decide(context.Background(), w.deps(), c)
	if err != nil || dec.Status != StatusOwnZone || dec.Reason != ReasonParentNotEligible {
		t.Fatalf("decision = %+v err=%v", dec, err)
	}

	// The same when the PARENT changes owner.
	c.UserID = "u1"
	w.domains["example.com"].UserID = "u3"
	if _, got, _ = MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], nil, nil); len(got) != 0 {
		t.Fatalf("parent owner change must drop the child too: %v", got)
	}
}

// An ancestor merges before its descendants whatever the names sort like, so
// it is never dropped for colliding with a descendant merged ahead of it.
func TestMergeChildren_AncestorBeforeDescendant(t *testing.T) {
	w := newWorld()
	w.add("example.com", "u1")
	z := w.add("z.example.com", "u1")
	z.DNSInParentZone = yes()
	d := w.add("a.z.example.com", "u1") // sorts before z.example.com
	d.DNSInParentZone = yes()
	w.records["z-z.example.com"] = []models.DNSRecord{{Name: "@", Type: "A", Content: "192.0.2.1", IsEnabled: true}}
	w.records["z-a.z.example.com"] = []models.DNSRecord{{Name: "@", Type: "A", Content: "192.0.2.2", IsEnabled: true}}

	out, got, err := MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := mergedNames(got)
	if len(names) != 2 || names[0] != "z.example.com" || names[1] != "a.z.example.com" {
		t.Fatalf("merged = %v, want ancestor first", names)
	}
	if len(out) == 0 {
		t.Fatal("no records")
	}
}

// A child recorded in the parent that collides at merge time stops the parent's
// push instead of being dropped from it.
func TestMergeChildren_RecordedChildCollisionFailsClosed(t *testing.T) {
	w := newWorld()
	w.add("example.com", "u1")
	c := w.add("blog.example.com", "u1")
	c.DNSInParentZone = yes()
	pid := "z-example.com"
	w.zones[c.ID].PublishedInZoneID = &pid
	w.records["z-blog.example.com"] = []models.DNSRecord{{Name: "@", Type: "A", Content: "192.0.2.9", IsEnabled: true}}

	base := []dnscompile.Record{{Name: "blog.example.com", Type: "A", Content: "192.0.2.1"}} // appears after the decision was read
	if _, _, err := MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], base, nil); err == nil {
		t.Fatal("a recorded child that collides must fail the merge")
	}

	// A child that is not recorded in the parent yet is just left in its own zone.
	w.zones[c.ID].PublishedInZoneID = nil
	_, got, err := MergeChildren(context.Background(), w.deps(), w.zones["d-example.com"], base, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("unrecorded child: %v %v", got, err)
	}
}
