package reconciler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/webmailbranding"
)

// webmailBrandingMinInterval is the least time between two sends. A send
// that changes the branding restarts webmail for every domain, so saves
// closer together than this wait and go out as one.
const webmailBrandingMinInterval = 5 * time.Minute

// WithWebmailBranding injects the domains' webmail branding (GH #2502).
func (r *Reconciler) WithWebmailBranding(repo repository.DomainWebmailBrandingRepository) *Reconciler {
	r.webmailBranding = repo
	return r
}

// reconcileWebmailBranding sends webmail its branding: the server-wide
// brand text, which the agent pairs with the panel's logos, and the entry of
// every domain whose branding applies (an administrator set it, or the
// owner's package has webmail branding). The agent writes them to webmail's
// branding environment file and restarts webmail only when that changed.
//
// It also sends every domain's webmail address (mail_hosts), which the agent
// has Bulwark trust on a server without a public IPv4 address. The panel mail
// hostname is not sent, but it is in the fingerprint: a switchover removes the
// server list from that file (webmail.jmap_url.apply), and this writes it again.
//
// It is the only sender: every call carries the whole branding, so many
// saves cost one webmail restart. It sends at most once in
// webmailBrandingMinInterval. A save runs it at once (WebmailBrandingSoon);
// a change it holds back for the interval goes out when the interval ends.
// A domain's branding can drop out while its row stays
// (its owner's package lost webmail branding); the pictures of a domain with
// no row any more (it was deleted) are removed here.
func (r *Reconciler) reconcileWebmailBranding(ctx context.Context) {
	if r.agent == nil || r.serverSettings == nil || r.webmailBranding == nil {
		return
	}
	brandText, mailHostname := "", ""
	var logos []any
	s, err := r.settingsGet(ctx)
	switch {
	case err == nil && s != nil:
		// Saving it only trims it; the agent refuses a control character.
		brandText = agentwire.CleanWebmailBrandingText(s.PanelBrandText)
		mailHostname = models.EffectiveMailHostname(s.MailHostname, s.Hostname)
		// The agent reads the logo files itself; their size and time make
		// a new upload a change.
		for _, p := range []string{s.LogoLightPath, s.LogoDarkPath} {
			logos = append(logos, fileStamp(p))
		}
	case errors.Is(err, repository.ErrNotFound):
	default:
		r.log.Warn("reconcile webmail branding: server settings", "err", err)
		return
	}
	rows, err := r.webmailBranding.ListAll(ctx)
	if err != nil {
		r.log.Warn("reconcile webmail branding: list", "err", err)
		return
	}
	// A failed lookup sends nothing: hosts that come and go with it would each
	// time restart webmail.
	mailHosts, err := r.webmailMailHosts(ctx, s)
	if err != nil {
		r.log.Warn("reconcile webmail branding: list webmail domains", "err", err)
		return
	}
	dir := r.webmailBrandingDir
	if dir == "" {
		dir = webmailbranding.Dir
	}
	keep := make(map[string]bool, len(rows))
	for _, row := range rows {
		keep[row.DomainID] = true
	}
	if err := webmailbranding.Prune(dir, keep); err != nil {
		r.log.Warn("reconcile webmail branding: remove a deleted domain's pictures", "err", err)
	}
	// Webmail's environment has room for only so much branding: whole
	// accounts' entries that would not fit are left out of what is sent,
	// recomputed from the rows on every pass.
	domains, dropped := webmailbranding.FitAgentDomains(rows)
	params := map[string]any{
		"brand_text": brandText,
		"domains":    domains,
		"mail_hosts": mailHosts,
	}
	key := fingerprint(map[string]any{"params": params, "logos": logos, "mail_hostname": mailHostname})
	r.webmailBrandingMu.Lock()
	defer r.webmailBrandingMu.Unlock()
	defer func() { r.syncWebmailBrandingNotices(ctx, dropped) }()
	if due := r.webmailBrandingDue(time.Now()); due.After(time.Now()) {
		// A change waits for the interval to pass, then goes out at once
		// rather than on the first pass after it.
		if key != r.webmailBrandingSentKey {
			r.retryWebmailBrandingAt(due)
		}
		return
	}
	_, _ = r.project(ctx, PhaseWebmailBranding, "jabali-webmail", key, false, func() error {
		callCtx, cancel := context.WithTimeout(ctx, webmailAgentTimeout)
		defer cancel()
		if _, err := r.agent.Call(callCtx, "webmail.branding.apply", params); err != nil {
			r.log.Warn("reconcile webmail branding: apply failed", "err", err)
			// The agent keeps the previous file when it finds the branding
			// over its size budget (an older agent, or another budget).
			var ae *agentwire.AgentError
			r.webmailBrandingRefused = errors.As(err, &ae) && ae.Code == agentwire.CodeFailedPrecondition
			return err
		}
		r.webmailBrandingRefused = false
		r.webmailBrandingSent.Store(time.Now().UnixNano())
		r.webmailBrandingSentKey = key
		return nil
	})
}

// webmailBrandingNoticeKind is the notification kind of both notices below.
const webmailBrandingNoticeKind = "webmail.branding.too_large"

// syncWebmailBrandingNotices tells the owner of every account whose
// branding was left out, and the administrator while anything is, once each:
// a notice is sent when its account first appears in the left-out set and
// not again while it stays there. An account that left the set (its
// branding shrank, or was removed) is forgotten, so a later drop is told
// again. Called with webmailBrandingMu held.
func (r *Reconciler) syncWebmailBrandingNotices(ctx context.Context, dropped []webmailbranding.DroppedAccount) {
	want := make(map[string]notifications.Envelope, len(dropped)+1)
	for _, d := range dropped {
		want["user:"+d.UserID] = notifications.Envelope{
			EventKind: webmailBrandingNoticeKind,
			Severity:  "warning",
			UserID:    d.UserID,
			Title:     "Your webmail branding is too large to apply",
			Body:      "Your webmail branding is too large to apply. Remove some domains' branding so the rest can be shown.",
		}
	}
	if len(dropped) > 0 || r.webmailBrandingRefused {
		body := fmt.Sprintf("The webmail branding of %d account(s) was left out because it is too large to apply; their owners were told to remove some of it.", len(dropped))
		if len(dropped) == 0 {
			body = "Webmail refused its branding as too large to apply, so the previous branding stays."
		}
		want["admin"] = notifications.Envelope{
			EventKind: webmailBrandingNoticeKind,
			Severity:  "warning",
			Title:     "Webmail branding is too large to apply",
			Body:      body,
		}
	}
	for k := range r.webmailBrandingNoticed {
		if _, ok := want[k]; !ok {
			delete(r.webmailBrandingNoticed, k)
		}
	}
	publish := r.webmailBrandingPublish
	if publish == nil && r.notificationQueue != nil {
		publish = func(ctx context.Context, env notifications.Envelope) error {
			_, err := r.notificationQueue.Publish(ctx, env)
			return err
		}
	}
	if publish == nil {
		return
	}
	for k, env := range want {
		if r.webmailBrandingNoticed[k] {
			continue
		}
		if err := publish(ctx, env); err != nil {
			r.log.Warn("reconcile webmail branding: notice not sent", "err", err)
			continue // tried again on the next pass
		}
		if r.webmailBrandingNoticed == nil {
			r.webmailBrandingNoticed = map[string]bool{}
		}
		r.webmailBrandingNoticed[k] = true
	}
}

// WebmailBrandingSoon has the branding sent to webmail now, out of band,
// instead of on the next pass (GH #2502: a save shows at once). It returns
// about when webmail shows it: now, or when webmailBrandingMinInterval has
// passed since the last send, which is when a change held back goes out. Safe
// to call from request handlers: it never waits for a send under way.
func (r *Reconciler) WebmailBrandingSoon() time.Time {
	r.ScheduleResource(ResourceKey{Kind: KindWebmailBranding})
	return r.webmailBrandingDue(time.Now())
}

// webmailBrandingDue is the earliest time the branding may be sent again: now,
// or webmailBrandingMinInterval after the last send.
func (r *Reconciler) webmailBrandingDue(now time.Time) time.Time {
	if sent := r.webmailBrandingSent.Load(); sent != 0 {
		if due := time.Unix(0, sent).Add(webmailBrandingMinInterval); due.After(now) {
			return due
		}
	}
	return now
}

// retryWebmailBrandingAt schedules the phase out of band at due, unless that
// is already scheduled. Called with webmailBrandingMu held.
func (r *Reconciler) retryWebmailBrandingAt(due time.Time) {
	if !r.webmailBrandingRetryAt.Before(due) {
		return
	}
	r.webmailBrandingRetryAt = due
	after := r.webmailBrandingAfterFunc
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	// A moment past due, so the pass is not still inside the interval.
	after(time.Until(due)+time.Second, func() {
		r.ScheduleResource(ResourceKey{Kind: KindWebmailBranding})
	})
}

// fileStamp is a file's path, size and modification time, or only its path
// when it is missing.
func fileStamp(path string) []any {
	if path == "" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return []any{path}
	}
	return []any{path, fi.Size(), fi.ModTime().UTC().Format(time.RFC3339Nano)}
}
