package reconciler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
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
	r.reconcileUserEgress(ctx)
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
		return nil
	}

	// --- resolver sync ---
	users := make([]map[string]any, 0)
	for _, row := range rows {
		if !row.Egress {
			continue
		}
		if r.users == nil {
			continue
		}
		u, uErr := r.users.FindByID(ctx, row.UserID)
		if uErr != nil || u == nil || u.Username == nil || *u.Username == "" || u.LinuxUID == nil {
			r.log.Warn("containment: skipping contained user for resolver sync — missing uid or username",
				"user_id", row.UserID, "error", uErr)
			continue
		}
		users = append(users, map[string]any{
			"uid":      *u.LinuxUID,
			"username": *u.Username,
		})
	}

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

	// --- mail hold sync ---
	if r.serverSettings == nil {
		return warnings
	}
	sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
	srv, sErr := r.settingsGet(sctx)
	scancel()
	if sErr != nil || srv == nil || !srv.MailEnabled {
		return warnings
	}

	mailNames := r.collectContainedMailDomains(ctx, rows)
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
// aliases. At most 5000 names; more triggers a Warn and sends none.
func (r *Reconciler) collectContainedMailDomains(ctx context.Context, rows []models.AccountContainment) []string {
	seen := map[string]bool{}
	for _, row := range rows {
		if !row.Mail {
			continue
		}
		domains, _, err := r.domains.ListByUserID(ctx, row.UserID, repository.ListOptions{Limit: 10000})
		if err != nil {
			r.log.Warn("containment: list domains for contained user failed",
				"user_id", row.UserID, "error", err)
			continue
		}
		for _, d := range domains {
			name := strings.ToLower(d.Name)
			if domainops.ValidateDomainName(name) != nil {
				continue
			}
			if !seen[name] {
				seen[name] = true
			}
			if r.webDomainAliases != nil {
				aliases, _ := r.webDomainAliases.ListHostnamesByDomainID(ctx, d.ID)
				for _, a := range aliases {
					a = strings.ToLower(a)
					if domainops.ValidateDomainName(a) != nil {
						continue
					}
					if !seen[a] {
						seen[a] = true
					}
				}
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
		return nil
	}

	return names
}
