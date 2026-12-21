package reconciler

import (
	"context"
	"errors"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const botExemptAgentTimeout = 30 * time.Second

// reconcileBotChallengeExempt keeps the per-domain AppSec bot-detection
// opt-out in sync. Every pass it writes the exempt-hosts state file
// (write-on-diff) from the domains flagged bot_challenge_exempt, expanding
// each to www.<domain>; and, while server-wide bot detection is ON, it asks
// the agent to re-render jabali-bot-exempt.
//
// The agent call is made EVERY pass, not only on a change: refresh_exempt is
// itself write-on-diff (render → memcmp → reload only on a real diff), so the
// steady-state cost is one cheap NDJSON round-trip, and convergence is
// guaranteed even if a single dispatch fails while the agent is busy — a
// change-triggered call would drop that update forever (feedback_per_tick_
// idempotent_loops). Same precedent as the webmail loop's per-pass
// service.start. Off ⇒ the exempt config isn't composed into the acquis, so
// there is nothing to reload and we skip the agent entirely.
func (r *Reconciler) reconcileBotChallengeExempt(ctx context.Context) {
	domains, _, err := r.domains.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("bot-exempt reconcile: list domains", "err", err)
		return
	}
	var exempt, include []string
	for i := range domains {
		n := domains[i].Name
		if domains[i].BotChallengeExempt {
			exempt = append(exempt, n, "www."+n)
		}
		if domains[i].BotChallengeInclude {
			include = append(include, n, "www."+n)
		}
	}
	if _, err := appseccfg.WriteBotExemptHosts(appseccfg.BotExemptHostsPath, exempt); err != nil {
		r.log.Warn("bot-exempt reconcile: write exempt state file", "err", err)
		// fall through: still try to refresh from whatever is on disk.
	}
	// GH #2328: per-path opt-outs. A failed listing keeps the file as it is.
	if r.botChallengeExclusions != nil {
		if rows, err := r.botChallengeExclusions.List(ctx); err != nil {
			r.log.Warn("bot-exempt reconcile: list path exclusions", "err", err)
		} else if _, err := appseccfg.WriteBotExemptPaths(appseccfg.BotExemptPathsPath, botPathExclusionsFor(domains, rows)); err != nil {
			r.log.Warn("bot-exempt reconcile: write path state file", "err", err)
		}
	}
	if _, err := appseccfg.WriteBotIncludeHosts(appseccfg.BotIncludeHostsPath, include); err != nil {
		r.log.Warn("bot-exempt reconcile: write include state file", "err", err)
	}

	r.refreshBotExempt(ctx)
}

// refreshBotExempt is the per-pass agent call of reconcileBotChallengeExempt,
// made only while server-wide bot detection is on. It carries the bot
// challenge page (the bot_challenge page template, or the built-in page when
// the row is missing or empty) on EVERY call, not hash-gated here: the agent
// writes on a diff, so a page saved while detection was off, or a CrowdSec
// upgrade to 1.8.3, lands on the next pass.
func (r *Reconciler) refreshBotExempt(ctx context.Context) {
	if r.serverSettings == nil {
		return
	}
	s, err := r.settingsGet(ctx)
	if err != nil || s == nil {
		return
	}
	if s.AppSecBotDetection == "" || s.AppSecBotDetection == "off" {
		return
	}
	params := map[string]any{
		"challenge_page": repository.DefaultPageTemplateBody(models.PageTemplateBotChallenge),
	}
	if r.pageTemplates != nil {
		pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
		row, err := r.pageTemplateGet(pctx, models.PageTemplateBotChallenge)
		pcancel()
		switch {
		case err == nil && row != nil && row.Content != "":
			params["challenge_page"] = row.Content
		case err != nil && !errors.Is(err, repository.ErrNotFound):
			// A failed read is not a missing row. Sending the built-in page
			// would replace the admin's page for a pass, and reload CrowdSec
			// twice; without a page the agent keeps the file it has.
			r.log.Warn("bot-exempt reconcile: read the bot challenge page", "err", err)
			delete(params, "challenge_page")
		}
	}
	rctx, cancel := context.WithTimeout(ctx, botExemptAgentTimeout)
	defer cancel()
	if _, err := r.agent.Call(rctx, "security.crowdsec.appsec.botdetection.refresh_exempt", params); err != nil {
		r.log.Warn("bot-exempt reconcile: refresh_exempt", "err", err)
	}
}

// botPathExclusionsFor expands the per-path opt-out rows (GH #2328) to one
// state-file entry per host, the domain and www.<domain>, as the whole-domain
// opt-out does. Rows of a domain missing from domains are left out.
func botPathExclusionsFor(domains []models.Domain, rows []models.BotChallengeExclusion) []appseccfg.BotPathExclusion {
	names := make(map[string]string, len(domains))
	for i := range domains {
		names[domains[i].ID] = strings.ToLower(domains[i].Name)
	}
	out := []appseccfg.BotPathExclusion{}
	for _, row := range rows {
		name, ok := names[row.DomainID]
		if !ok {
			continue
		}
		for _, host := range []string{name, "www." + name} {
			out = append(out, appseccfg.BotPathExclusion{Host: host, PathPrefix: row.PathPrefix, Methods: row.MethodList()})
		}
	}
	return out
}
