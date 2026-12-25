package reconciler

import (
	"context"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/nginxrules"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
)

// tenantRuleDirectives compiles the domain's typed nginx rules. A domain whose
// CURRENT owner is not an admin (a reseller counts as non-admin) skips each
// rewrite rule that fails the tenant check, so a rule saved before the check
// existed stops rendering. The skip is logged by domain id and rule index (never
// the rule text) and the owner is told once per domain; the owner is told again
// only after the rules were all fine in between. A domain with no known owner is
// checked like a tenant's, with nobody to notify.
func (r *Reconciler) tenantRuleDirectives(ctx context.Context, domain *models.Domain, owner *models.User) string {
	if owner != nil && owner.IsAdmin {
		return nginxrules.Compile(domain)
	}
	safe, skipped := nginxrules.WithoutUnsafeTenantRewrites(domain)
	if owner == nil {
		if len(skipped) == 0 {
			return nginxrules.Compile(domain)
		}
		r.log.Warn("tenant rewrite rule not applied", "domain_id", domain.ID, "rule_indexes", skipped)
		return nginxrules.Compile(safe)
	}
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
	if len(skipped) == 0 {
		return nginxrules.Compile(domain)
	}
	r.log.Warn("tenant rewrite rule not applied", "domain_id", domain.ID, "rule_indexes", skipped)
	if !told {
		r.publishRewriteSkipped(ctx, owner.ID, domain)
	}
	return nginxrules.Compile(safe)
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
