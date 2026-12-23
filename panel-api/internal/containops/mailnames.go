package containops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/net/idna"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// containedDomainRe is the exact pattern the agent uses to validate a
// domain name in mail.contained.sync. A name that does not match is refused
// by the agent and would make it refuse the entire list, so we must filter
// them out on the panel side before sending.
var containedDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)+$`)

// MaxMailNames and mailDomainListLimit bound a mail.contained.sync list.
const (
	MaxMailNames        = 5000
	mailDomainListLimit = 10000
)

// ErrTooManyMailNames means a contained user has more mail domain names than
// one containment list can hold; retrying never helps.
var ErrTooManyMailNames = errors.New("too many mail domain names to record")

// MailDomainLister is the slice of DomainRepository MailDomainNames needs.
type MailDomainLister interface {
	ListByUserID(ctx context.Context, userID string, opts repository.ListOptions) ([]models.Domain, int64, error)
}

// MailAliasLister is the slice of WebDomainAliasRepository MailDomainNames
// needs. A nil one means no alias expansion.
type MailAliasLister interface {
	ListHostnamesByDomainID(ctx context.Context, domainID string) ([]string, error)
}

// MailNameDeps are the repositories MailDomainNames reads.
type MailNameDeps struct {
	Domains MailDomainLister
	Aliases MailAliasLister
	Log     *slog.Logger
}

func (d MailNameDeps) warn(msg string, args ...any) {
	if d.Log != nil {
		d.Log.Warn(msg, args...)
	}
}

// MailDomainNames returns the lowercased, deduped, sorted domain names owned
// by the given users, including their web-domain aliases. At most
// MaxMailNames names; more returns an error so the caller skips the sync this
// pass. Names are filtered with the agent's exact validation pattern and IDN
// U-labels are converted to A-labels. Names that cannot be accepted are
// returned in leftOut so the caller can surface them as warnings without
// blocking the sync. Any repository error returns no names.
func MailDomainNames(ctx context.Context, d MailNameDeps, userIDs []string) (names []string, leftOut []string, err error) {
	if len(userIDs) > 0 && d.Domains == nil {
		return nil, nil, fmt.Errorf("mail domain names: domain repository is not wired")
	}
	seen := map[string]bool{}
	for _, userID := range userIDs {
		domains, total, listErr := d.Domains.ListByUserID(ctx, userID, repository.ListOptions{Limit: mailDomainListLimit})
		if listErr != nil {
			d.warn("containment: list domains for contained user failed",
				"user_id", userID, "error", listErr)
			return nil, leftOut, fmt.Errorf("list domains for user %s: %w", userID, listErr)
		}
		if total > int64(len(domains)) {
			return nil, leftOut, fmt.Errorf("domains for user %s exceed %d: %w", userID, mailDomainListLimit, ErrTooManyMailNames)
		}
		for _, dom := range domains {
			domainLeftOut, aErr := addMailDomain(ctx, d, dom.ID, dom.Name, seen, true)
			leftOut = append(leftOut, domainLeftOut...)
			if aErr != nil {
				return nil, leftOut, aErr
			}
		}
	}

	names = make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)

	if len(names) > MaxMailNames {
		d.warn("containment: too many contained mail domains — sending none; will retry next pass",
			"count", len(names))
		return nil, leftOut, fmt.Errorf("too many domains: %d: %w", len(names), ErrTooManyMailNames)
	}
	return names, leftOut, nil
}

// CheckMailName lowercases a domain name, drops one trailing dot, converts
// U-labels to A-labels via IDNA, and filters it through the agent's exact
// validation pattern. It returns the name to send, or an empty name and the
// reason it was refused.
func CheckMailName(raw string) (name, refusal string) {
	name = strings.ToLower(raw)
	name = strings.TrimSuffix(name, ".")
	// domainops.ValidateDomainName only accepts ASCII names (IDNs are stored
	// as xn-- A-labels), so this conversion is defence for other sources
	// such as web-domain aliases.
	if !isASCII(name) {
		ascii, idnErr := idna.Lookup.ToASCII(name)
		if idnErr != nil {
			return "", name + " refused by name check (IDN: " + idnErr.Error() + ")"
		}
		name = ascii
	}
	if !containedDomainRe.MatchString(name) {
		return "", name + " refused by name check"
	}
	return name, ""
}

// addMailDomain adds one name to seen after CheckMailName; a refused name is
// appended to leftOut and the rest of the list is still sent. Repository
// errors (alias lookup) still block. When expandAliases is true, web-domain
// aliases are also collected (only for original domain names, not aliases
// themselves, to prevent recursion) — even when the domain's own name is
// refused.
func addMailDomain(ctx context.Context, d MailNameDeps, domainID, raw string, seen map[string]bool, expandAliases bool) (leftOut []string, err error) {
	name, refusal := CheckMailName(raw)
	if refusal != "" {
		d.warn("containment: skipping mail domain — refused by name check",
			"domain_id", domainID, "reason", refusal)
		leftOut = append(leftOut, refusal)
	} else {
		seen[name] = true
	}
	if expandAliases && d.Aliases != nil {
		aliases, aErr := d.Aliases.ListHostnamesByDomainID(ctx, domainID)
		if aErr != nil {
			d.warn("containment: list aliases for domain failed",
				"domain_id", domainID, "error", aErr)
			return leftOut, fmt.Errorf("list aliases for domain %s: %w", domainID, aErr)
		}
		for _, a := range aliases {
			aliasLeftOut, aliasErr := addMailDomain(ctx, d, domainID, a, seen, false)
			leftOut = append(leftOut, aliasLeftOut...)
			if aliasErr != nil {
				return leftOut, aliasErr
			}
		}
	}
	return leftOut, nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}
