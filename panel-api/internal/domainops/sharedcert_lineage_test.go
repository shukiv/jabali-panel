package domainops

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type fakeLineages struct {
	rows []models.SharedCertificate
	err  error
}

func (f fakeLineages) ListAll(context.Context) ([]models.SharedCertificate, error) {
	return f.rows, f.err
}

type fakeNameDomains map[string]*models.Domain

func (f fakeNameDomains) FindByName(_ context.Context, n string) (*models.Domain, error) {
	if d, ok := f[n]; ok {
		return d, nil
	}
	return nil, repository.ErrNotFound
}

func TestSharedCertLineageCollision(t *testing.T) {
	certs := fakeLineages{rows: []models.SharedCertificate{{Name: "*.preview.host.test"}, {Name: "plain.test"}}}
	for _, tc := range []struct {
		name   string
		reader SharedCertLineageLister
		domain string
		want   bool
	}{
		{"the lineage of a wildcard", certs, "wildcard.preview.host.test", true},
		{"case and trailing dot", certs, " Wildcard.Preview.Host.Test. ", true},
		{"the wildcard base itself", certs, "preview.host.test", false},
		{"a name under the base", certs, "shop.preview.host.test", false},
		{"unrelated", certs, "wildcard.other.test", false},
		{"unwired", nil, "wildcard.preview.host.test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SharedCertLineageCollision(context.Background(), tc.reader, tc.domain)
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestSharedCertLineageCollision_ReadErrorFailsClosed(t *testing.T) {
	_, err := SharedCertLineageCollision(context.Background(), fakeLineages{err: errors.New("db down")}, "wildcard.x.test")
	if err == nil {
		t.Fatal("a read error must be returned")
	}
}

func TestCheckName_RefusesSharedCertLineage(t *testing.T) {
	certs := fakeLineages{rows: []models.SharedCertificate{{Name: "*.x.test"}}}
	err := CheckName(context.Background(), NameCheckDeps{SharedLineages: certs}, "wildcard.x.test", "u1", true)
	if !errors.Is(err, ErrDomainConflictsSharedCert) {
		t.Fatalf("err = %v, want ErrDomainConflictsSharedCert", err)
	}
	err = CheckName(context.Background(), NameCheckDeps{SharedLineages: fakeLineages{err: errors.New("db down")}}, "shop.x.test", "u1", true)
	if !errors.Is(err, ErrSharedCertLineageLookup) {
		t.Fatalf("err = %v, want ErrSharedCertLineageLookup", err)
	}
	if err := CheckName(context.Background(), NameCheckDeps{SharedLineages: certs}, "shop.x.test", "u1", true); err != nil {
		t.Fatalf("an unrelated name was refused: %v", err)
	}
}

func TestSharedCertNameCollision(t *testing.T) {
	ctx := context.Background()
	wild := &models.SharedCertificate{Name: "*.x.test"}
	taken := fakeNameDomains{"wildcard.x.test": {ID: "d1", Name: "wildcard.x.test"}}
	if clash, err := SharedCertNameCollision(ctx, wild, taken, nil); err != nil || !clash {
		t.Fatalf("a domain named wildcard.x.test must clash, got %v, %v", clash, err)
	}
	if clash, err := SharedCertNameCollision(ctx, wild, fakeNameDomains{}, nil); err != nil || clash {
		t.Fatalf("a free name must not clash, got %v, %v", clash, err)
	}
	// A certificate without a wildcard is the certificate of that very host.
	if clash, err := SharedCertNameCollision(ctx, &models.SharedCertificate{Name: "shop.x.test"}, fakeNameDomains{"shop.x.test": {}}, nil); err != nil || clash {
		t.Fatalf("a plain name must not clash with its own domain, got %v, %v", clash, err)
	}
}
