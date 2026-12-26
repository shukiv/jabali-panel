package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnscompile"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2846: the DNS-01 hook pushes where a zone's records are live.

type pzWorld struct {
	domains map[string]*models.Domain
	zones   map[string]*models.DNSZone
	records map[string][]models.DNSRecord
	pushed  []pzPush
}

type pzPush struct {
	zone    string
	records []dnscompile.Record
}

func (w *pzWorld) FindByID(_ context.Context, id string) (*models.Domain, error) {
	if d, ok := w.domains[id]; ok {
		return d, nil
	}
	return nil, repository.ErrNotFound
}

func (w *pzWorld) FindByName(_ context.Context, name string) (*models.Domain, error) {
	for _, d := range w.domains {
		if d.Name == name {
			return d, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (w *pzWorld) FindStrictSubdomains(_ context.Context, name string) ([]models.Domain, error) {
	var out []models.Domain
	for _, d := range w.domains {
		if strings.HasSuffix(d.Name, "."+name) {
			out = append(out, *d)
		}
	}
	return out, nil
}

type pzZones struct{ *pzWorld }

func (w pzZones) FindByID(_ context.Context, id string) (*models.DNSZone, error) {
	for _, z := range w.zones {
		if z.ID == id {
			return z, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (w pzZones) FindByDomainID(_ context.Context, id string) (*models.DNSZone, error) {
	if z, ok := w.zones[id]; ok {
		return z, nil
	}
	return nil, repository.ErrNotFound
}

func (w pzZones) UpdateSerial(context.Context, string, int64) error { return nil }

type pzRecords struct{ *pzWorld }

func (w pzRecords) ListByZoneID(_ context.Context, id string) ([]models.DNSRecord, error) {
	return w.records[id], nil
}

func (w *pzWorld) env() zonePushEnv {
	return zonePushEnv{
		domains: w, zones: pzZones{w}, records: pzRecords{w}, children: w,
		call: func(_ context.Context, cmd string, params any) (json.RawMessage, error) {
			if cmd != "dns.zone.upsert" {
				return nil, errors.New("unexpected " + cmd)
			}
			m := params.(map[string]any)
			w.pushed = append(w.pushed, pzPush{zone: m["zone"].(string), records: m["records"].([]dnscompile.Record)})
			return nil, nil
		},
	}
}

func (w *pzWorld) add(name string, published *string) (*models.Domain, *models.DNSZone) {
	yes := true
	d := &models.Domain{ID: "d-" + name, Name: name, UserID: "u1", DNSInParentZone: &yes}
	d.OwnershipStatus = models.OwnershipVerified
	z := &models.DNSZone{ID: "z-" + name, DomainID: d.ID, Name: name, IsEnabled: true, PublishedInZoneID: published}
	w.domains[d.ID] = d
	w.zones[d.ID] = z
	return d, z
}

func newPZWorld() *pzWorld {
	return &pzWorld{domains: map[string]*models.Domain{}, zones: map[string]*models.DNSZone{}, records: map[string][]models.DNSRecord{}}
}

func pzHasRecord(recs []dnscompile.Record, name, typ string) bool {
	for _, r := range recs {
		if r.Name == name && r.Type == typ {
			return true
		}
	}
	return false
}

func TestACMEHook_MergedChildChallengeIsPushedInParentZone(t *testing.T) {
	w := newPZWorld()
	parentID := "z-example.com"
	w.add("example.com", nil)
	_, child := w.add("blog.example.com", &parentID)
	w.records["z-example.com"] = []models.DNSRecord{{ZoneID: "z-example.com", Name: "@", Type: "A", Content: "192.0.2.1", TTL: 300, IsEnabled: true}}
	w.records[child.ID] = []models.DNSRecord{{ZoneID: child.ID, Name: "_acme-challenge", Type: "TXT", Content: "tok", TTL: 60, IsEnabled: true}}

	if err := pushLiveZone(context.Background(), w.env(), child, &models.ServerSettings{}, nil, nil); err != nil {
		t.Fatalf("pushLiveZone: %v", err)
	}
	if len(w.pushed) != 1 || w.pushed[0].zone != "example.com" {
		t.Fatalf("pushed %+v, want one push of example.com", w.pushed)
	}
	recs := w.pushed[0].records
	if !pzHasRecord(recs, "_acme-challenge.blog.example.com", "TXT") {
		t.Fatalf("challenge missing from the parent push: %+v", recs)
	}
	if !pzHasRecord(recs, "example.com", "A") {
		t.Fatalf("the parent's own record dropped from the push: %+v", recs)
	}
	if child.PublishedInZoneID == nil || *child.PublishedInZoneID != parentID {
		t.Fatal("the hook changed published_in_zone_id")
	}
}

func TestACMEHook_PushGateRunsOnTheParentZone(t *testing.T) {
	w := newPZWorld()
	parentID := "z-example.com"
	parent, _ := w.add("example.com", nil)
	_, child := w.add("blog.example.com", &parentID)
	parent.OwnershipStatus = models.OwnershipPending // the zone actually pushed is not proven

	err := pushLiveZone(context.Background(), w.env(), child, &models.ServerSettings{}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "example.com") {
		t.Fatalf("err = %v, want a refusal naming the parent zone", err)
	}
	if len(w.pushed) != 0 {
		t.Fatalf("pushed %+v", w.pushed)
	}
}

func TestACMEHook_UnmergedZoneIsPushedAsItself(t *testing.T) {
	w := newPZWorld()
	w.add("example.com", nil)
	_, child := w.add("blog.example.com", nil)
	if err := pushLiveZone(context.Background(), w.env(), child, &models.ServerSettings{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(w.pushed) != 1 || w.pushed[0].zone != "blog.example.com" {
		t.Fatalf("pushed %+v, want the zone itself", w.pushed)
	}
}

// A parent pushed by the hook keeps its merged children in the push.
func TestACMEHook_ParentPushKeepsMergedChildren(t *testing.T) {
	w := newPZWorld()
	parentID := "z-example.com"
	_, parent := w.add("example.com", nil)
	_, child := w.add("blog.example.com", &parentID)
	w.records[child.ID] = []models.DNSRecord{{ZoneID: child.ID, Name: "@", Type: "A", Content: "192.0.2.9", TTL: 300, IsEnabled: true}}
	if err := pushLiveZone(context.Background(), w.env(), parent, &models.ServerSettings{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !pzHasRecord(w.pushed[0].records, "blog.example.com", "A") {
		t.Fatalf("merged child dropped by the hook's parent push: %+v", w.pushed[0].records)
	}
}
