package domainops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

var (
	// ErrDomainConflictsSharedCert: the name is the certificate lineage of a
	// shared certificate (wildcard.<d> for *.<d>).
	ErrDomainConflictsSharedCert = errors.New("domainops: the name is reserved by a server certificate")
	// ErrSharedCertLineageLookup wraps a shared-certificate read error (the guard
	// fails closed).
	ErrSharedCertLineageLookup = errors.New("domainops: shared certificate lookup failed")
)

// SharedCertLineageLister reads every shared certificate.
type SharedCertLineageLister interface {
	ListAll(ctx context.Context) ([]models.SharedCertificate, error)
}

// SharedCertLineageCollision reports whether name is the certbot lineage name
// of a shared certificate. certbot names a lineage by its bare name, so a
// domain, alias or app host of that name would share files with the
// certificate: the shared one lives in wildcard.<d> for *.<d>. A nil reader
// means shared certificates are unwired and nothing collides. A read error is
// returned so the caller fails closed.
func SharedCertLineageCollision(ctx context.Context, certs SharedCertLineageLister, name string) (bool, error) {
	if certs == nil {
		return false, nil
	}
	name = trimDot(NormalizeDomainName(name))
	if name == "" {
		return false, nil
	}
	rows, err := certs.ListAll(ctx)
	if err != nil {
		return false, fmt.Errorf("read shared certificates: %w", err)
	}
	for i := range rows {
		if trimDot(NormalizeDomainName(rows[i].ACMELineageName())) == name {
			return true, nil
		}
	}
	return false, nil
}

// DomainNameFinder looks a domain up by exact name.
type DomainNameFinder interface {
	FindByName(ctx context.Context, name string) (*models.Domain, error)
}

// SharedCertNameCollision is the reverse direction: whether a domain, web
// alias or Docker app host already has the lineage name of the shared
// certificate cert would add.
func SharedCertNameCollision(ctx context.Context, cert *models.SharedCertificate, domains DomainNameFinder, aliases AliasHostnameFinder) (bool, error) {
	if !strings.HasPrefix(cert.Name, "*.") {
		// A name without a wildcard is the certificate for that very host,
		// and its lineage is that host's own.
		return false, nil
	}
	name := trimDot(NormalizeDomainName(cert.ACMELineageName()))
	if name == "" {
		return false, nil
	}
	if domains != nil {
		d, err := domains.FindByName(ctx, name)
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return false, fmt.Errorf("read domain: %w", err)
		}
		if err == nil && d != nil {
			return true, nil
		}
	}
	if aliases != nil {
		if _, clash, err := AliasCollision(ctx, aliases, name); err != nil {
			return false, err
		} else if clash {
			return true, nil
		}
	}
	return false, nil
}

func trimDot(s string) string {
	for len(s) > 0 && s[len(s)-1] == '.' {
		s = s[:len(s)-1]
	}
	return s
}
