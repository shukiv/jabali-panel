package reconciler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const containResync = 10 * time.Minute

// containedDomainRe is the exact pattern the agent uses to validate a
// domain name in mail.contained.sync. A name that does not match is refused
// by the agent and would make it refuse the entire list, so we must filter
// them out on the panel side before sending.
var containedDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)+$`)

// ApplyContainment runs the egress pass and the containment resolver+mail sync
// under containMu so an in-flight reconcile pass never interleaves with a
// contain call (C2a). Returns warnings for the caller to surface.
func (r *Reconciler) ApplyContainment(ctx context.Context) []string {
	r.containMu.Lock()
	defer r.containMu.Unlock()

	var warnings []string
	egressWarnings := r.reconcileUserEgress(ctx)
	warnings = append(warnings, egressWarnings...)
	w := r.reconcileContainment(ctx)
	warnings = append(warnings, w...)
	return warnings
}

// reconcileContainment syncs the resolver block list and the mail hold list
// from the contained accounts to the agent (C2a). Every pass, even when the
// list is empty. Skipped when the containment repo is not wired.
// Caller must hold containMu.
func (r *Reconciler) reconcileContainment(ctx context.Context) []string {
	if r.accountContainments == nil || r.agent == nil {
		return nil
	}

	var warnings []string
	rows, err := r.accountContainments.ListAll(ctx)
	if err != nil {
		r.log.Warn("containment: list contained accounts failed", "error", err)
		return []string{"containment_not_applied: " + err.Error()}
	}

	hasMail := false
	for _, row := range rows {
		if row.Mail {
			hasMail = true
			break
		}
	}

	// --- resolver sync ---
	var resolverBlockedErr error
	users := make([]map[string]any, 0)
	for _, row := range rows {
		if !row.Egress {
			continue
		}
		if r.users == nil {
			continue
		}
		u, uErr := r.users.FindByID(ctx, row.UserID)
		if uErr != nil {
			if !errors.Is(uErr, repository.ErrNotFound) {
				resolverBlockedErr = uErr
			}
			r.log.Warn("containment: skipping contained user for resolver sync — user lookup error",
				"user_id", row.UserID, "error", uErr)
			continue
		}
		if u.Username == nil || *u.Username == "" || u.LinuxUID == nil {
			id := row.UserID
			name := id
			if u.Username != nil && *u.Username != "" {
				name = *u.Username
			}
			warnings = append(warnings, "resolver_block_not_applied: "+name+" has no uid")
			r.log.Warn("containment: skipping contained user for resolver sync — missing uid or username",
				"user_id", row.UserID)
			continue
		}
		users = append(users, map[string]any{
			"uid":      *u.LinuxUID,
			"username": *u.Username,
		})
	}

	if resolverBlockedErr != nil {
		r.log.Warn("containment: skipping resolver sync — user lookup failed", "error", resolverBlockedErr)
		warnings = append(warnings, "resolver_block_not_applied: "+resolverBlockedErr.Error())
	} else {
		resolverPayload := map[string]any{"users": users}
		resolverJSON, _ := json.Marshal(resolverPayload)
		resolverSum := fmt.Sprintf("%x", sha256.Sum256(resolverJSON))

		sendResolver := resolverSum != r.containResolverSum || time.Since(r.containResolverAt) > containResync

		if sendResolver {
			dispatchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, agentErr := r.agent.Call(dispatchCtx, "contain.resolver.sync", resolverPayload)
			cancel()
			if agentErr != nil {
				r.log.Warn("containment: resolver sync failed", "error", agentErr)
				warnings = append(warnings, "resolver_block_not_applied: "+agentErr.Error())
			} else {
				r.containResolverSum = resolverSum
				r.containResolverAt = time.Now()
			}
		}
	}

	// --- mail hold sync ---
	if r.serverSettings == nil {
		return warnings
	}
	sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
	srv, sErr := r.settingsGet(sctx)
	scancel()
	if sErr != nil || srv == nil {
		if hasMail {
			detail := "settings unavailable"
			if sErr != nil {
				detail = sErr.Error()
			}
			r.log.Warn("containment: skipping mail hold sync — server settings read failed", "error", sErr)
			warnings = append(warnings, "mail_hold_not_applied: "+detail)
		}
		return warnings
	}
	if !srv.MailEnabled {
		return warnings
	}

	mailNames, mailErr := r.collectContainedMailDomains(ctx, rows)
	if mailErr != nil {
		r.log.Warn("containment: skipping mail hold sync — domain collection failed", "error", mailErr)
		warnings = append(warnings, "mail_hold_not_applied: "+mailErr.Error())
		return warnings
	}

	mailHash := sha256.Sum256([]byte(strings.Join(mailNames, "\n")))
	mailSum := hex.EncodeToString(mailHash[:])

	sendMail := mailSum != r.containMailSum || time.Since(r.containMailAt) > containResync

	if sendMail {
		dispatchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, agentErr := r.agent.Call(dispatchCtx, "mail.contained.sync", map[string]any{"domains": mailNames})
		cancel()
		if agentErr != nil {
			r.log.Warn("containment: mail hold sync failed", "error", agentErr)
			warnings = append(warnings, "mail_hold_not_applied: "+agentErr.Error())
		} else {
			r.containMailSum = mailSum
			r.containMailAt = time.Now()
		}
	}

	return warnings
}

// collectContainedMailDomains returns the lowercased, deduped, sorted domain
// names whose owners have mail=1 containment, including their web-domain
// aliases. At most 5000 names; more returns an error so the caller skips the
// sync this pass. Names are filtered with the agent's exact validation pattern
// and IDN U-labels are converted to A-labels.
func (r *Reconciler) collectContainedMailDomains(ctx context.Context, rows []models.AccountContainment) ([]string, error) {
	seen := map[string]bool{}
	for _, row := range rows {
		if !row.Mail {
			continue
		}
		domains, _, err := r.domains.ListByUserID(ctx, row.UserID, repository.ListOptions{Limit: 10000})
		if err != nil {
			r.log.Warn("containment: list domains for contained user failed",
				"user_id", row.UserID, "error", err)
			return nil, fmt.Errorf("list domains for user %s: %w", row.UserID, err)
		}
		for _, d := range domains {
			if aErr := r.addMailDomain(d.ID, d.Name, seen, true); aErr != nil {
				return nil, aErr
			}
		}
	}

	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)

	if len(names) > 5000 {
		r.log.Warn("containment: too many contained mail domains — sending none; will retry next pass",
			"count", len(names))
		return nil, fmt.Errorf("too many domains: %d", len(names))
	}

	return names, nil
}

// addMailDomain lowercases a domain name, drops one trailing dot, converts
// U-labels to A-labels via IDNA, and then filters through the agent's
// exact validation pattern. Names that do not pass are logged and skipped.
// When expandAliases is true, web-domain aliases are also collected (only
// for original domain names, not aliases themselves, to prevent recursion).
func (r *Reconciler) addMailDomain(domainID, raw string, seen map[string]bool, expandAliases bool) error {
	name := strings.ToLower(raw)
	name = strings.TrimSuffix(name, ".")
	// domainops.ValidateDomainName only accepts ASCII names (IDNs are stored
	// as xn-- A-labels), so this conversion is defence for other sources
	// such as web-domain aliases.
	if !isASCII(name) {
		ascii, err := idna.Lookup.ToASCII(name)
		if err != nil {
			r.log.Warn("containment: skipping mail domain — IDN conversion failed",
				"domain_id", domainID, "name", name, "error", err)
			return fmt.Errorf("idn conversion failed for %s: %w", name, err)
		}
		name = ascii
	}
	if !containedDomainRe.MatchString(name) {
		r.log.Warn("containment: skipping mail domain — refused by name check",
			"domain_id", domainID, "name", name)
		// A name that fails the pattern is left out with a warning; the
		// rest of the list is still sent (the name-check filter is not a
		// hard block like a repo error).
		return nil
	}
	if !seen[name] {
		seen[name] = true
	}
	if expandAliases && r.webDomainAliases != nil {
		aliases, aErr := r.webDomainAliases.ListHostnamesByDomainID(context.TODO(), domainID)
		if aErr != nil {
			r.log.Warn("containment: list aliases for domain failed",
				"domain_id", domainID, "error", aErr)
			return fmt.Errorf("list aliases for domain %s: %w", domainID, aErr)
		}
		for _, a := range aliases {
			if err := r.addMailDomain(domainID, a, seen, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}
