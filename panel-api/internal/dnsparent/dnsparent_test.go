package dnsparent

import (
	"context"
	"errors"
	"testing"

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
		DefaultInParent: func(context.Context) (bool, error) { return w.def, w.err },
	}
}

type wDomains world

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
