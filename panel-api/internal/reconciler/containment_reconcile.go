package reconciler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const containResync = 10 * time.Minute

// ApplyContainment runs the egress pass and the containment resolver+mail sync
// under containMu so an in-flight reconcile pass never interleaves with a
// contain call (C2a). Returns warnings for the caller to surface.
func (r *Reconciler) ApplyContainment(ctx context.Context) []string {
	r.containMu.Lock()
	defer r.containMu.Unlock()

	var warnings []string
	// The tombstones are listed once and shared by the three lists.
	tombs := r.loadContainTombstones(ctx)
	if w := tombs.warning(); w != "" {
		warnings = append(warnings, w)
	}
	egressWarnings, containedIDs := r.reconcileUserEgressWith(ctx, tombs)
	warnings = append(warnings, egressWarnings...)
	w := r.reconcileContainmentWith(ctx, tombs)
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
	return r.reconcileContainmentWith(ctx, r.loadContainTombstones(ctx))
}

// reconcileContainmentWith is reconcileContainment with the pass's tombstones:
// a deleted account whose Linux account is not gone yet stays in the resolver
// and mail lists. Caller must hold containMu.
func (r *Reconciler) reconcileContainmentWith(ctx context.Context, tombs containTombstones) []string {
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

	hasMail := tombs.hasMail()
	for _, row := range rows {
		if row.Mail {
			hasMail = true
			break
		}
	}

	// --- resolver sync ---
	var resolverBlockedErr error
	hasEgressRow := tombs.hasEgress()
	for _, row := range rows {
		if row.Egress {
			hasEgressRow = true
			break
		}
	}
	if tombs.err != nil {
		// List rule: no resolver call while the tombstone list is unknown.
		r.log.Warn("containment: skipping resolver sync — tombstones unreadable", "error", tombs.err)
	} else if hasEgressRow && r.users == nil {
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

		if resolverBlockedErr == nil {
			add, tw, tErr := r.resolverTombstoneUsers(ctx, tombs, users)
			warnings = append(warnings, tw...)
			users = append(users, add...)
			resolverBlockedErr = tErr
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
					// The agent always answers with a body; an empty one is as
					// unreadable as bad JSON, so the sum is not stored.
					var hasWarnings bool
					var resp struct {
						Warnings []string `json:"warnings"`
					}
					if err := json.Unmarshal(raw, &resp); err == nil && len(raw) > 0 {
						for _, w := range resp.Warnings {
							warnings = append(warnings, "resolver_block_not_applied: "+w)
						}
						hasWarnings = len(resp.Warnings) > 0
					} else {
						warnings = append(warnings, "resolver_block_not_applied: unreadable agent response")
						hasWarnings = true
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
	if tombs.err != nil {
		return warnings
	}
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
	if mailErr == nil {
		var tombNames, tombLeft []string
		tombNames, tombLeft, mailErr = r.mailTombstoneNames(ctx, tombs)
		leftOut = append(leftOut, tombLeft...)
		if mailErr == nil && len(tombNames) > 0 {
			merged := map[string]bool{}
			for _, n := range mailNames {
				merged[n] = true
			}
			for _, n := range tombNames {
				merged[n] = true
			}
			mailNames = mailNames[:0:0]
			for n := range merged {
				mailNames = append(mailNames, n)
			}
			sort.Strings(mailNames)
			if len(mailNames) > containops.MaxMailNames {
				mailErr = fmt.Errorf("too many domains: %d", len(mailNames))
			}
		}
	}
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

// collectContainedMailDomains returns the mail names of the accounts whose
// containment holds mail, through the builder the delete path shares
// (containops.MailDomainNames).
func (r *Reconciler) collectContainedMailDomains(ctx context.Context, rows []models.AccountContainment) (names []string, leftOut []string, err error) {
	var userIDs []string
	for _, row := range rows {
		if row.Mail {
			userIDs = append(userIDs, row.UserID)
		}
	}
	return containops.MailDomainNames(ctx, containops.MailNameDeps{
		Domains: r.domains, Aliases: r.webDomainAliases, Log: r.log,
	}, userIDs)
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
