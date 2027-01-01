package reconciler

import (
	"context"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nginxrules"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
)

// tenantRuleDirectives filters rewrites and folder aliases for the current
// tenant. Only rewrite skips notify the owner. Without a known home, no
// folder alias is applied.
func (r *Reconciler) tenantRuleDirectives(ctx context.Context, domain *models.Domain, owner *models.User) string {
	if owner != nil && owner.IsAdmin {
		return nginxrules.Compile(domain)
	}
	safe, skipped := nginxrules.WithoutUnsafeTenantRewrites(domain)
	if len(skipped) > 0 {
		r.log.Warn("tenant rewrite rule not applied", "domain_id", domain.ID, "rule_indexes", skipped)
	}
	home := ""
	if owner != nil && owner.Username != nil && *owner.Username != "" {
		home = "/home/" + *owner.Username + "/"
	}
	if kept, aliases := safe.NginxRules.WithoutAliasesOutside(home); len(aliases) > 0 {
		// Log indexes in the stored list, before the rewrite filter.
		offset := 0
		for i, index := range aliases {
			for offset < len(skipped) && skipped[offset] <= index+offset {
				offset++
			}
			aliases[i] = index + offset
		}
		r.log.Warn("tenant alias rule not applied", "domain_id", domain.ID, "rule_indexes", aliases)
		cp := *safe
		cp.NginxRules = kept
		safe = &cp
	}
	if owner != nil {
		r.notifyRewriteSkips(ctx, owner.ID, domain, skipped)
	}
	return nginxrules.Compile(safe)
}

func (r *Reconciler) notifyRewriteSkips(ctx context.Context, ownerID string, domain *models.Domain, skipped []int) {
	r.rewriteNotifyMu.Lock()
	_, told := r.rewriteNotified[domain.ID]
	switch {
	case len(skipped) == 0:
		delete(r.rewriteNotified, domain.ID)
	case !told:
		if r.rewriteNotified == nil {
			r.rewriteNotified = map[string]struct{}{}
		}
		r.rewriteNotified[domain.ID] = struct{}{}
	}
	r.rewriteNotifyMu.Unlock()
	if len(skipped) > 0 && !told {
		r.publishRewriteSkipped(ctx, ownerID, domain)
	}
}

func (r *Reconciler) publishRewriteSkipped(ctx context.Context, userID string, domain *models.Domain) {
	env := notifications.Envelope{
		EventKind: "domain.rewrite.skipped",
		Severity:  "warning",
		UserID:    userID,
		Title:     "A rewrite rule is not applied",
		Body:      "A rewrite rule on " + domain.Name + " is not applied because its target doesn't fit the allowed form. Edit it under the domain's Rewrite rules: an internal rewrite may use $1–$9 only after the ?, and a redirect may use them anywhere.",
		Deeplink:  "/jabali-panel/domains",
	}
	if r.rewriteNotifySink != nil {
		r.rewriteNotifySink(ctx, env)
		return
	}
	if r.notificationQueue == nil {
		return
	}
	_, _ = r.notificationQueue.Publish(ctx, env)
}
