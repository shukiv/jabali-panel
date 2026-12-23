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

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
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
	egressWarnings, containedIDs := r.reconcileUserEgress(ctx)
	warnings = append(warnings, egressWarnings...)
	w := r.reconcileContainment(ctx)
	warnings = append(warnings, w...)

	if r.accountContainments != nil && containedIDs != nil {
		rows, err := r.accountContainments.ListAll(ctx)
		if err != nil {
			warnings = append(warnings, "egress_not_applied: could not check contained users for an egress policy: "+err.Error())
		} else {
			for _, row := range rows {
				if !row.Egress {
					continue
				}
				if !containedIDs[row.UserID] {
					name := row.UserID
					if r.users != nil {
						if u, uErr := r.users.FindByID(ctx, row.UserID); uErr == nil && u.Username != nil && *u.Username != "" {
							name = *u.Username
						}
					}
					warnings = append(warnings, "egress_not_applied: "+name+" has no egress policy")
				}
			}
		}
	}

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
	warnings = append(warnings, r.holdSiteOffline(ctx, rows)...)

	hasMail := false
	for _, row := range rows {
		if row.Mail {
			hasMail = true
			break
		}
	}

	// --- resolver sync ---
	var resolverBlockedErr error
	hasEgressRow := false
	for _, row := range rows {
		if row.Egress {
			hasEgressRow = true
			break
		}
	}
	if hasEgressRow && r.users == nil {
		warnings = append(warnings, "resolver_block_not_applied: users repository not wired")
	} else if r.users != nil {
		users := make([]map[string]any, 0)
		for _, row := range rows {
			if !row.Egress {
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
				raw, agentErr := r.agent.Call(dispatchCtx, "contain.resolver.sync", resolverPayload)
				cancel()
				if agentErr != nil {
					r.log.Warn("containment: resolver sync failed", "error", agentErr)
					warnings = append(warnings, "resolver_block_not_applied: "+agentErr.Error())
				} else {
					var hasWarnings bool
					if len(raw) > 0 {
						var resp struct {
							Warnings []string `json:"warnings"`
						}
						if err := json.Unmarshal(raw, &resp); err == nil {
							for _, w := range resp.Warnings {
								warnings = append(warnings, "resolver_block_not_applied: "+w)
							}
							hasWarnings = len(resp.Warnings) > 0
						} else {
							warnings = append(warnings, "resolver_block_not_applied: unreadable agent response")
							hasWarnings = true
						}
					}
					if !hasWarnings {
						r.containResolverSum = resolverSum
						r.containResolverAt = time.Now()
					}
				}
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

	mailNames, leftOut, mailErr := r.collectContainedMailDomains(ctx, rows)
	for _, lo := range leftOut {
		warnings = append(warnings, "mail_hold_not_applied: "+lo)
	}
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
// and IDN U-labels are converted to A-labels. Names that cannot be accepted
// are returned in leftOut so the caller can surface them as warnings without
// blocking the sync.
func (r *Reconciler) collectContainedMailDomains(ctx context.Context, rows []models.AccountContainment) (names []string, leftOut []string, err error) {
	seen := map[string]bool{}
	for _, row := range rows {
		if !row.Mail {
			continue
		}
		domains, total, listErr := r.domains.ListByUserID(ctx, row.UserID, repository.ListOptions{Limit: 10000})
		if listErr != nil {
			r.log.Warn("containment: list domains for contained user failed",
				"user_id", row.UserID, "error", listErr)
			return nil, leftOut, fmt.Errorf("list domains for user %s: %w", row.UserID, listErr)
		}
		if total > int64(len(domains)) {
			return nil, leftOut, fmt.Errorf("domains for user %s exceed 10000", row.UserID)
		}
		for _, d := range domains {
			domainLeftOut, aErr := r.addMailDomain(ctx, d.ID, d.Name, seen, true)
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

	if len(names) > 5000 {
		r.log.Warn("containment: too many contained mail domains — sending none; will retry next pass",
			"count", len(names))
		return nil, leftOut, fmt.Errorf("too many domains: %d", len(names))
	}

	return names, leftOut, nil
}

// addMailDomain lowercases a domain name, drops one trailing dot, converts
// U-labels to A-labels via IDNA, and then filters through the agent's
// exact validation pattern. Names that do not pass are appended to leftOut
// so the caller can surface them as warnings; the rest of the list is still
// sent. Repository errors (alias lookup) still block.
// When expandAliases is true, web-domain aliases are also collected (only
// for original domain names, not aliases themselves, to prevent recursion)
// — even when the domain's own name is refused.
func (r *Reconciler) addMailDomain(ctx context.Context, domainID, raw string, seen map[string]bool, expandAliases bool) (leftOut []string, err error) {
	name := strings.ToLower(raw)
	name = strings.TrimSuffix(name, ".")
	// domainops.ValidateDomainName only accepts ASCII names (IDNs are stored
	// as xn-- A-labels), so this conversion is defence for other sources
	// such as web-domain aliases.
	refused := false
	if !isASCII(name) {
		ascii, idnErr := idna.Lookup.ToASCII(name)
		if idnErr != nil {
			r.log.Warn("containment: skipping mail domain — IDN conversion failed",
				"domain_id", domainID, "name", name, "error", idnErr)
			leftOut = append(leftOut, name+" refused by name check (IDN: "+idnErr.Error()+")")
			refused = true
		} else {
			name = ascii
		}
	}
	if !refused && !containedDomainRe.MatchString(name) {
		r.log.Warn("containment: skipping mail domain — refused by name check",
			"domain_id", domainID, "name", name)
		leftOut = append(leftOut, name+" refused by name check")
		refused = true
	}
	if !refused && !seen[name] {
		seen[name] = true
	}
	if expandAliases && r.webDomainAliases != nil {
		aliases, aErr := r.webDomainAliases.ListHostnamesByDomainID(ctx, domainID)
		if aErr != nil {
			r.log.Warn("containment: list aliases for domain failed",
				"domain_id", domainID, "error", aErr)
			return leftOut, fmt.Errorf("list aliases for domain %s: %w", domainID, aErr)
		}
		for _, a := range aliases {
			aliasLeftOut, aliasErr := r.addMailDomain(ctx, domainID, a, seen, false)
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

// holdSiteOffline re-applies the site_offline hold of every contained account
// on each pass, so a domain a backup restore, a stale update or the quota
// release switched on, or an app started during an apply, goes offline again.
// Caller must hold containMu.
func (r *Reconciler) holdSiteOffline(ctx context.Context, rows []models.AccountContainment) []string {
	site := containops.SiteEffects{Domains: r.domains, Apps: r.pythonApps, Agent: r.agent, Users: r.users}
	var warnings []string
	for _, row := range rows {
		if !row.SiteOffline {
			continue
		}
		for _, w := range site.Hold(ctx, row.UserID) {
			warnings = append(warnings, "site_offline_hold("+row.UserID+"): "+w)
		}
	}
	return warnings
}
