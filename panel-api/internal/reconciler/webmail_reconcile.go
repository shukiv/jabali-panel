package reconciler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// webmail_reconcile.go: per-domain mail.<domain> nginx vhost convergence
// (M6 Step 8). The reconciler walks every domain on each tick; domains
// with email_enabled=1 get their vhost written via the agent, domains
// that are disabled OR missing get their vhost removed. All calls are
// idempotent on the agent side (content-hash gated) so the no-change
// steady state is just one cheap Read per domain.
//
// Why this lives in the reconciler (not the email_enable HTTP handler):
//
//   - The handler flips email_enabled=1 then calls an agent to register
//     DKIM. If the agent-side vhost write fails, we still want the
//     flag flipped — email is on; Bulwark just isn't serving yet.
//     Reconciler catches up on the next tick.
//   - It makes the after-a-restore / after-agent-crash path trivial:
//     the DB is the source of truth, one tick repairs every vhost.
//   - It doesn't couple the HTTP path to nginx reload latency.
//
// SSL note: v1 passes the main domain's cert paths to the agent. That
// cert probably doesn't list mail.<domain> as a SAN — browsers will
// warn. A proper ACME-for-mail.<domain> flow is M6.1 follow-on.

// webmailAgentTimeout bounds each agent call. Matches nginx's own
// reload budget (reloads can take a few seconds on hosts with many
// vhosts because worker shutdown is serial).
const webmailAgentTimeout = 30 * time.Second

// webmailHostsPath is the AppSec webmail-hosts state file; a var so tests
// can point it at a temp file.
var webmailHostsPath = appseccfg.WebmailHostsPath

// reconcileWebmailVhosts is invoked from ReconcileAll. Errors are
// logged per-domain and don't abort the sweep; the next tick retries.
// listWebmailDomains lists all domains for the webmail reconcile pass.
func (r *Reconciler) listWebmailDomains(ctx context.Context) ([]models.Domain, error) {
	domains, _, err := r.domains.List(ctx, repository.ListOptions{Limit: 10000})
	return domains, err
}

func (r *Reconciler) reconcileWebmailVhosts(ctx context.Context) {
	// GH #316 / #760: webmail disabled server-wide → stop AND disable the
	// Bulwark daemon on every way out of this pass, including an install
	// without ACME/SSL wired (sslCerts == nil) — otherwise disabling webmail
	// left the Node process running (#760). `disable` (not just stop) so it
	// also stays down across reboots. The domains keep their mail vhosts,
	// without the webmail app (GH #2082).
	serverOff := false
	if r.serverSettings != nil && r.agent != nil {
		if s, sErr := r.settingsGet(ctx); sErr == nil && s != nil && !s.WebmailEnabled {
			serverOff = true
		}
	}

	if r.sslCerts == nil {
		// Without SSL cert paths we can't render a :443 server (ssl_certificate
		// is required). With webmail off server-wide, a domain with mail still
		// keeps the :80 block its mail certificate needs (GH #2082).
		if serverOff {
			r.keepMailChallengesWithoutSSL(ctx)
			r.convergeWebmailDaemon(ctx, false)
		}
		return
	}
	if r.domains == nil {
		if serverOff {
			r.convergeWebmailDaemon(ctx, false)
		}
		return
	}

	domains, err := r.listWebmailDomains(ctx)
	if err != nil {
		r.log.Error("webmail reconcile: list domains", "err", err)
		if serverOff {
			r.convergeWebmailDaemon(ctx, false)
		}
		return
	}

	// A failed lookup leaves every user's webmail on: a transient DB blip must
	// never tear down every tenant's webmail vhost.
	webmailOffUsers, _ := r.webmailOffUsers(ctx)

	anyWebmail := false
	webmailHosts := make([]string, 0, len(domains)*2)
	for i := range domains {
		d := &domains[i]
		// GH #1816: no mail vhost (mail.<name>) for an unproven name.
		if !d.EmailEnabled || ownershipPending(d) {
			r.removeWebmailVhost(ctx, d.Name)
			continue
		}
		// GH #2082: with webmail off the domain keeps its mail vhost without
		// the webmail app, so mail apps still find autoconfig, CalDAV/CardDAV
		// and JMAP on mail.<domain>.
		webmail := !serverOff && domainServesWebmail(d, webmailOffUsers)
		anyWebmail = anyWebmail || webmail
		if r.applyWebmailVhost(ctx, d, webmail) {
			// The :80 block alone has nothing for AppSec to exempt.
			continue
		}
		// Mirror what the agent's mail vhost template emits as
		// server_name: mail.<dom> + autoconfig.<dom> + autodiscover.<dom>.
		// Panel-primary
		// also serves the bare panel hostname but that's never a
		// public WAF-bypass target — it's the panel itself and
		// already covered by the /api/v1/ allowlist. Without webmail the
		// exemption is still needed: CalDAV/CardDAV methods (PROPFIND,
		// REPORT) otherwise trip CRS rule 911100.
		webmailHosts = append(webmailHosts, "mail."+d.Name, "autoconfig."+d.Name, "autodiscover."+d.Name)
		// GH #2380: the panel-primary mail vhost also answers an applied
		// custom mail hostname (JAB-390), and Bulwark's JMAP URL points at
		// it. Left out, AppSec inspected webmail there: an HTML message
		// sent from it scored as XSS and banned the sender's IP.
		if d.IsPanelPrimary {
			if extra, ok := panelPrimaryExtraMailName(r.webmailSettings(ctx), d); ok {
				webmailHosts = append(webmailHosts, extra)
			}
		}
	}

	// Write the AppSec webmail-allowlist state file every pass.
	// internal/appseccfg.Render reads this file via LoadWebmailHosts
	// to assemble the on_match block — so CRS rule 911100 doesn't
	// 403 Bulwark's PUT /api/auth/session on the webmail vhosts.
	// Write-on-diff returns changed=true only on real changes; the
	// steady-state cost is a single stat + memcmp. Errors here
	// don't fail the reconcile sweep: the AppSec config still has
	// the previous allowlist on disk, which is the safe state.
	if _, err := appseccfg.WriteWebmailHosts(webmailHostsPath, webmailHosts); err != nil {
		r.log.Warn("webmail reconcile: write webmail-hosts.list", "err", err)
	} else {
		r.refreshAppSecConfig(ctx, webmailHosts)
	}

	// Ensure the Bulwark daemon itself is running whenever any tenant
	// has webmail. domain.email_enable starts it the first time,
	// but on a clean exit (Restart=on-failure used to leave the unit
	// inactive — fixed alongside this loop by switching to
	// Restart=always) or a manual stop, nothing else converges. The
	// agent's service.start verb is idempotent: a no-op when the unit
	// is already active.
	if serverOff {
		r.convergeWebmailDaemon(ctx, false)
	} else if anyWebmail {
		r.convergeWebmailDaemon(ctx, true)
	}
}

// webmailOffUsers is the users whose hosting package has webmail off (GH
// #1628). A user who is not in it has webmail on.
//
// No package (PackageID nil) or a dangling package id (package deleted) means
// webmail on. Keeping webmail on for a package-less account is a deliberate
// #1628 exception to #282's privileged-feature DENY default, decided in the
// entitlement plan (webmail is a convenience surface, not a hardening clamp).
//
// The per-user toggle (users.webmail_enabled, #316) is retired and not read:
// its OFF intent was backfilled down to domains.webmail_enabled (migration
// 000301), which domainServesWebmail checks.
//
// A failed lookup is logged and returned with a set that lacks it.
func (r *Reconciler) webmailOffUsers(ctx context.Context) (map[string]bool, error) {
	off := map[string]bool{}
	offPackages := map[string]bool{}
	var errs []error
	if r.packages != nil {
		if pkgs, _, err := r.packages.List(ctx, repository.ListOptions{Limit: 100000}); err == nil {
			for i := range pkgs {
				if !pkgs[i].WebmailEnabled {
					offPackages[pkgs[i].ID] = true
				}
			}
		} else {
			r.log.Warn("webmail reconcile: list packages for entitlement gate", "err", err)
			errs = append(errs, err)
		}
	}
	if r.users != nil {
		if users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 100000}); err == nil {
			for i := range users {
				if users[i].PackageID != nil && offPackages[*users[i].PackageID] {
					off[users[i].ID] = true
				}
			}
		} else {
			r.log.Warn("webmail reconcile: list users for package entitlement gate", "err", err)
			errs = append(errs, err)
		}
	}
	return off, errors.Join(errs...)
}

// domainServesWebmail reports whether d's mail vhost has the webmail app,
// with webmail on server-wide. GH #1816: an unproven name has no mail vhost.
func domainServesWebmail(d *models.Domain, offUsers map[string]bool) bool {
	return d.EmailEnabled && !ownershipPending(d) && d.WebmailEnabled && !offUsers[d.UserID]
}

// webmailMailHosts is mail.<domain> of every domain whose mail vhost serves
// webmail, sorted. The agent refuses a whole branding call over one host it
// doesn't take, so such a host is left out.
func (r *Reconciler) webmailMailHosts(ctx context.Context, s *models.ServerSettings) ([]string, error) {
	hosts := []string{}
	// Without SSL wired no :443 vhost is rendered (reconcileWebmailVhosts).
	if r.domains == nil || r.sslCerts == nil || (s != nil && !s.WebmailEnabled) {
		return hosts, nil
	}
	domains, err := r.listWebmailDomains(ctx)
	if err != nil {
		return nil, err
	}
	offUsers, err := r.webmailOffUsers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range domains {
		host := "mail." + strings.ToLower(domains[i].Name)
		if domainServesWebmail(&domains[i], offUsers) && agentwire.ValidWebmailHost(host) {
			hosts = append(hosts, host)
		}
	}
	sort.Strings(hosts)
	return hosts, nil
}

// keepMailChallengesWithoutSSL handles webmail off server-wide on an install
// without SSL wired: no :443 server can be rendered, so a domain with mail
// keeps the :80 block alone for its mail certificate (GH #2082), any other
// mail vhost goes, and the AppSec webmail allowlist is cleared.
func (r *Reconciler) keepMailChallengesWithoutSSL(ctx context.Context) {
	if r.domains == nil {
		return
	}
	if domains, err := r.listWebmailDomains(ctx); err == nil {
		for i := range domains {
			if mailChallengeWanted(&domains[i]) {
				r.applyMailChallengeVhost(ctx, &domains[i])
			} else if domains[i].EmailEnabled {
				r.removeWebmailVhost(ctx, domains[i].Name)
			}
		}
	}
	if _, werr := appseccfg.WriteWebmailHosts(webmailHostsPath, nil); werr != nil {
		r.log.Warn("webmail reconcile: clear webmail-hosts.list", "err", werr)
	} else {
		r.refreshAppSecConfig(ctx, nil)
	}
}

// refreshAppSecConfig has the agent re-render the AppSec config from the
// webmail host list just written (GH #2380). Before, only an update or a
// geoblock, bot-detection or exclusion change did, so a new domain's webmail
// stayed inspected until then. The ledger keys it on the list: it runs when
// the list changes, after a panel restart, after a failed call, and on the
// phase's audit interval. The agent compares before it writes, and without
// AppSec set up it has nothing to do.
func (r *Reconciler) refreshAppSecConfig(ctx context.Context, hosts []string) {
	if r.agent == nil {
		return
	}
	key := append([]string{}, hosts...)
	sort.Strings(key)
	_, _ = r.project(ctx, PhaseAppSecWebmail, "jabali-appsec", fingerprint(key), false, func() error {
		callCtx, cancel := context.WithTimeout(ctx, webmailAgentTimeout)
		defer cancel()
		if _, err := r.agent.Call(callCtx, "security.crowdsec.appsec.refresh", map[string]any{}); err != nil {
			r.log.Warn("webmail reconcile: refresh the AppSec config", "err", err)
			return err
		}
		return nil
	})
}

// convergeWebmailDaemon starts and enables the Bulwark daemon (on) or stops
// and disables it (off). Enable pairs with start so the daemon survives a
// reboot, symmetric with the disable on the off path (#760). JAB-369: gated
// by the webmail.daemon phase; the state is stamped only when both calls
// succeed, so a half-applied transition is retried on the next tick. On the
// off path a unit that isn't installed counts as stopped and disabled (GH
// #2474): a server set up without webmail has none, and retrying every tick
// only logged two warnings a minute.
func (r *Reconciler) convergeWebmailDaemon(ctx context.Context, on bool) {
	verbs := []string{"service.stop", "service.disable"}
	if on {
		verbs = []string{"service.start", "service.enable"}
	}
	_, _ = r.project(ctx, PhaseWebmailDaemon, "jabali-webmail", fingerprint(verbs), false, func() error {
		callCtx, cancel := context.WithTimeout(ctx, webmailAgentTimeout)
		defer cancel()
		var errs []error
		for _, verb := range verbs {
			if _, err := r.agent.Call(callCtx, verb, map[string]any{"name": "jabali-webmail"}); err != nil {
				var ae *agent.AgentError
				if !on && errors.As(err, &ae) && ae.Code == agent.CodeNotFound {
					continue
				}
				r.log.Warn("webmail reconcile: "+verb+" jabali-webmail failed", "err", err)
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	})
}

// ReconcileWebmailVhosts runs the full webmail vhost convergence sweep once.
// Exported so the package-update handler can kick an immediate pass when an
// admin flips a package's webmail entitlement (GH #1628), instead of waiting
// up to a reconcile tick. It is the WHOLE sweep, not a per-user reconcile:
// the pass owns sweep-global side effects — the AppSec webmail-allowlist file
// (webmail-hosts.list, assembled from the full domain set) and the
// jabali-webmail daemon start/stop — that a per-user pass can't reproduce, so
// a per-user kick would leave a newly-gated vhost half-applied (e.g. 403'd by
// CRS 911100 until the next tick). Idempotent + content-hash gated on the
// agent side, so the steady-state cost of an extra pass is cheap.
func (r *Reconciler) ReconcileWebmailVhosts(ctx context.Context) {
	r.reconcileWebmailVhosts(ctx)
}

// panelPrimaryWebmailSSLPaths returns the cert/key for the panel-primary
// domain's mail vhost. That domain has no per-domain ssl_certificates row;
// its cert is the M32 panel-cert system's on-disk files. Prefer the
// dedicated panel-mail cert (Let's Encrypt on a real hostname); fall back
// to the panel hostname cert (self-signed on a .local/internal host, whose
// SAN already covers mail.<hostname> per M6.4). Empty when neither exists.
func panelPrimaryWebmailSSLPaths() (string, string, bool) {
	for _, pair := range [2][2]string{panelMailCertPair, panelHostCertPair} {
		if fileReadable(pair[0]) && fileReadable(pair[1]) {
			return pair[0], pair[1], true
		}
	}
	return "", "", false
}

// The panel mail and panel hostname certificate files (M32). Variables so
// tests can point them at a temp dir.
var (
	panelMailCertPair = [2]string{"/etc/jabali/tls/panel-mail.crt", "/etc/jabali/tls/panel-mail.key"}
	panelHostCertPair = [2]string{"/etc/jabali/tls/panel.crt", "/etc/jabali/tls/panel.key"}
)

func fileReadable(p string) bool {
	if _, err := os.Stat(p); err != nil {
		return false
	}
	return true
}

// applyWebmailVhost converges a mail domain's mail.<domain> vhost. With
// webmail off (GH #2082) the vhost leaves out the webmail app but keeps what
// mail apps use there: autoconfig/autodiscover, CalDAV/CardDAV, JMAP and the
// ACME challenge. When there is definitively no certificate to serve on :443,
// a domain with webmail off keeps the :80 block alone so its mail certificate
// can still be issued; a failed lookup changes nothing this tick. It reports
// whether the :80 block alone was chosen.
func (r *Reconciler) applyWebmailVhost(ctx context.Context, d *models.Domain, webmail bool) bool {
	settings := r.webmailSettings(ctx)
	certPath, keyPath, ok, lookupErr := r.webmailSSLPaths(ctx, d)
	if _, custom := panelPrimaryExtraMailName(settings, d); custom &&
		fileReadable(panelMailCertPair[0]) && fileReadable(panelMailCertPair[1]) {
		// JAB-390: this vhost also answers the applied custom mail
		// hostname, and Bulwark's JMAP URL points at it. Only the panel
		// mail certificate covers that name (the switchover issues it for
		// the custom name plus mail.<hostname>), so it wins over the
		// domain's own certificate. Without it on disk yet, keep the
		// domain's certificate rather than serve none.
		certPath, keyPath, ok = panelMailCertPair[0], panelMailCertPair[1], true
	}
	if !ok && d.IsPanelPrimary {
		// The panel-primary domain (e.g. mx.jabali-panel.com) has no
		// per-domain ssl_certificates row — its mail cert lives in the
		// M32 panel-cert system on disk. Without this fallback the
		// panel-hostname webmail vhost (mail.<panel-host>) is never
		// built and the host falls to the default landing.
		certPath, keyPath, ok = panelPrimaryWebmailSSLPaths()
	}
	if !ok {
		if !webmail && lookupErr == nil && mailChallengeWanted(d) {
			r.applyMailChallengeVhost(ctx, d)
			return true
		}
		// No live cert on disk yet — the domain's ACME issuance may be
		// in-flight or M5 might not have run. Skip this tick; the next
		// reconcile pass will retry once the cert materialises.
		r.log.Debug("webmail reconcile: skipping vhost — no usable SSL cert on file",
			"domain_id", d.ID, "domain", d.Name, "lookup_err", lookupErr)
		r.setMailVhostLive(d.Name, false)
		return false
	}

	params := map[string]any{
		"domain_name":   d.Name,
		"ssl_cert_path": certPath,
		"ssl_key_path":  keyPath,
		// doc_root is the ACME HTTP-01 webroot for renewals targeting
		// mail.<domain>. Same path ssl.issue uses (-w domain.DocRoot)
		// so renewal challenge files land where nginx will serve them.
		"doc_root": d.DocRoot,
		// M6.6 / 2026-06-01: panel-primary mail vhost includes bare
		// PanelHostname in server_name so Bulwark's /api/auth/impersonate
		// upstream JMAP fetch (https://<panel-hostname>/jmap) routes
		// correctly. Without this, server-side fetch falls to nginx
		// default vhost and returns 500.
		"is_panel_primary": d.IsPanelPrimary,
	}
	if !webmail {
		params["no_webmail"] = true
	}
	// Exchange routes (Server Settings -> Mail). In the params, so a switch
	// changes the fingerprint and every mail vhost is re-rendered.
	if settings != nil && settings.MailExchangeEnabled {
		params["exchange"] = true
	}
	r.addMailVhostListenParams(ctx, d, params)
	addPanelMailHostnameParams(params, settings, d)
	// JAB-369: gated by the webmail.vhost phase. params is exactly what the
	// Agent receives, so any input to the vhost changes the fingerprint. The
	// domain's ID is in it too (GH #2082): a domain deleted and re-created
	// under the same name between two passes lost its vhost with the old row,
	// and must not be skipped as unchanged.
	_, err := r.project(ctx, PhaseWebmailVhost, d.Name, fingerprint(map[string]any{"domain_id": d.ID, "params": params}), false, func() error {
		callCtx, cancel := context.WithTimeout(ctx, webmailAgentTimeout)
		defer cancel()
		if _, err := r.agent.Call(callCtx, "webmail.vhost_apply", params); err != nil {
			r.log.Error("webmail reconcile: vhost_apply failed",
				"domain_id", d.ID, "domain", d.Name, "err", err)
			return err
		}
		return nil
	})
	// A skip means the Agent already holds this vhost; a failed apply may
	// have left none (the Agent drops a vhost that fails nginx -t).
	r.setMailVhostLive(d.Name, err == nil)
	return false
}

// addMailVhostListenParams sets listen_ipv4 / listen_ipv6 — same resolution
// as the apex vhost (M24). When the apex vhost binds a specific IP, the mail
// vhost MUST also bind that IP or it falls into nginx's wildcard pool (which
// gets ignored on IPs with at least one specific listener) and SNI for
// mail.<domain> lands on the wrong tenant's cert.
func (r *Reconciler) addMailVhostListenParams(ctx context.Context, d *models.Domain, params map[string]any) {
	if r.managedIPs == nil {
		return
	}
	if v4 := r.resolveListenIPAddress(ctx, d.ListenIPv4ID, "ipv4"); v4 != "" {
		params["listen_ipv4"] = v4
	}
	if v6 := r.resolveListenIPAddress(ctx, d.ListenIPv6ID, "ipv6"); v6 != "" {
		params["listen_ipv6"] = v6
	}
}

// mailChallengeWanted reports whether a domain without a webmail vhost still
// needs mail.<domain>:80 for Let's Encrypt (GH #2082): it has mail, its name
// is proven (GH #1816), and it is not the panel's own domain, whose mail
// certificate is the panel's and is checked on the server's default block.
func mailChallengeWanted(d *models.Domain) bool {
	return d.EmailEnabled && !ownershipPending(d) && !d.IsPanelPrimary
}

// applyMailChallengeVhost puts up mail.<domain>'s :80 block alone for a
// domain with mail but no webmail (GH #2082). With the vhost removed, Let's
// Encrypt's check for the domain's mail certificate landed on the server's
// default block and failed, so IMAP and SMTP on mail.<domain> never got a
// certificate naming it. The block serves the challenge webroots and
// redirects everything else; no webmail, DAV or autoconfig is served, and no
// certificate is needed. Same webmail.vhost ledger entry as the full vhost,
// so switching between the two is never skipped.
func (r *Reconciler) applyMailChallengeVhost(ctx context.Context, d *models.Domain) {
	params := map[string]any{
		"domain_name":    d.Name,
		"doc_root":       d.DocRoot,
		"challenge_only": true,
	}
	r.addMailVhostListenParams(ctx, d, params)
	_, err := r.project(ctx, PhaseWebmailVhost, d.Name, fingerprint(map[string]any{"domain_id": d.ID, "params": params}), false, func() error {
		callCtx, cancel := context.WithTimeout(ctx, webmailAgentTimeout)
		defer cancel()
		if _, err := r.agent.Call(callCtx, "webmail.vhost_apply", params); err != nil {
			r.log.Error("webmail reconcile: challenge-only vhost_apply failed",
				"domain_id", d.ID, "domain", d.Name, "err", err)
			return err
		}
		return nil
	})
	r.setMailVhostLive(d.Name, err == nil)
}

// removeWebmailVhost removes a domain's mail vhost. JAB-369: same
// webmail.vhost ledger entry as the apply, with the removal as its
// fingerprint, so a domain without webmail is not re-sent a removal on
// every tick, and a later apply for it is never skipped.
func (r *Reconciler) removeWebmailVhost(ctx context.Context, domainName string) {
	if domainName == "" {
		return
	}
	r.setMailVhostLive(domainName, false)
	params := map[string]any{"domain_name": domainName}
	_, _ = r.project(ctx, PhaseWebmailVhost, domainName, fingerprint(map[string]any{"remove": params}), false, func() error {
		callCtx, cancel := context.WithTimeout(ctx, webmailAgentTimeout)
		defer cancel()
		if _, err := r.agent.Call(callCtx, "webmail.vhost_remove", params); err != nil {
			// The remove path is idempotent; a failure here usually means
			// nginx itself is down. Log and move on — next tick retries.
			r.log.Error("webmail reconcile: vhost_remove failed",
				"domain", domainName, "err", err)
			return err
		}
		return nil
	})
}

// setMailVhostLive records whether domainName's mail vhost is in place, for
// the mail certificate pass (GH #2082).
func (r *Reconciler) setMailVhostLive(domainName string, live bool) {
	key := strings.ToLower(strings.TrimSpace(domainName))
	r.mailVhostMu.Lock()
	defer r.mailVhostMu.Unlock()
	if !live {
		delete(r.mailVhostLive, key)
		return
	}
	if r.mailVhostLive == nil {
		r.mailVhostLive = map[string]bool{}
	}
	r.mailVhostLive[key] = true
}

// mailVhostIsLive reports whether the webmail pass has domainName's mail
// vhost in place, so mail.<domain> answers Let's Encrypt's HTTP check here.
func (r *Reconciler) mailVhostIsLive(domainName string) bool {
	r.mailVhostMu.Lock()
	defer r.mailVhostMu.Unlock()
	return r.mailVhostLive[strings.ToLower(strings.TrimSpace(domainName))]
}

// webmailSettings returns the server settings row, or nil when settings
// aren't wired (fresh install) or can't be read.
func (r *Reconciler) webmailSettings(ctx context.Context) *models.ServerSettings {
	if r.serverSettings == nil {
		return nil
	}
	s, err := r.settingsGet(ctx)
	if err != nil {
		return nil
	}
	return s
}

// addPanelMailHostnameParams sets the panel-hostname params of a
// webmail.vhost_apply call. They install an nginx sub_filter that keeps the
// Bulwark SPA same-origin against the per-domain mail vhost it was loaded
// from — see the rendered vhost template for the why.
//
//   - panel_hostname: server_settings.hostname (e.g. mx.jabali-panel.com).
//   - panel_mail_hostname (JAB-390): the name Bulwark's JMAP URL carries —
//     the applied custom shared mail hostname, else mail.<hostname> — and so
//     the name the sub_filter rewrites.
//   - extra_server_names, panel-primary row only: an applied custom mail
//     hostname, which that vhost must also answer (its server_name already
//     covers mail.<hostname>).
//
// Nothing is set when s is nil.
func addPanelMailHostnameParams(params map[string]any, s *models.ServerSettings, d *models.Domain) {
	if s == nil {
		return
	}
	if s.Hostname != "" {
		params["panel_hostname"] = s.Hostname
	}
	if h := models.EffectiveMailHostname(s.MailHostname, s.Hostname); h != "" {
		params["panel_mail_hostname"] = h
	}
	if extra, ok := panelPrimaryExtraMailName(s, d); ok {
		params["extra_server_names"] = []string{extra}
	}
}

// panelPrimaryExtraMailName returns the applied custom mail hostname when d
// is the panel-primary domain and that name is not already its
// mail.<domain> server name — the extra name its mail vhost must answer.
func panelPrimaryExtraMailName(s *models.ServerSettings, d *models.Domain) (string, bool) {
	if s == nil || d == nil || !d.IsPanelPrimary {
		return "", false
	}
	applied, ok := models.AppliedMailHostname(s.MailHostname)
	if !ok || applied == models.PanelMailHostname(d.Name) {
		return "", false
	}
	return applied, true
}

// webmailSSLPaths returns the cert + key paths for a domain's webmail vhost.
// The domain's own certificate is the default: anything not REVOKED with both
// paths populated, the allow-list ReconcileOne uses for the main vhost.
//
// GH #2082: this vhost answers mail.<domain>. When the domain's website lives
// elsewhere (Wix, a CDN, another host) the apex never validates here, so the
// domain's own certificate stays a self-signed placeholder, while the
// per-domain mail certificate (M6.6) is a real one for mail.<domain>. The
// domain's certificate is therefore kept only when it is a real certificate
// naming mail.<domain>; otherwise an issued mail certificate wins. A real
// certificate that cannot be read is kept, as before.
//
// The error reports a failed lookup, which is not "no certificate": the
// caller must not treat a database blip as a domain without one.
func (r *Reconciler) webmailSSLPaths(ctx context.Context, d *models.Domain) (string, string, bool, error) {
	sslCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cert, err := r.sslCerts.FindByDomainID(sslCtx, d.ID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return "", "", false, err
	}
	if err == nil && cert != nil && cert.Status == models.SSLStatusRevoked {
		return "", "", false, nil
	}
	haveDomain := err == nil && cert != nil && cert.CertPath != nil && cert.KeyPath != nil
	if haveDomain && keepDomainCertForMail(cert.Status, *cert.CertPath, d.Name) {
		return *cert.CertPath, *cert.KeyPath, true, nil
	}
	certPath, keyPath, ok, mailErr := r.issuedMailCertPaths(sslCtx, d.ID)
	if ok {
		return certPath, keyPath, true, nil
	}
	if !haveDomain {
		return "", "", false, mailErr
	}
	// The panel-primary domain's own row is usually a self-signed
	// placeholder, its per-domain mail certificate is pruned, and the panel
	// refuses per-domain issuance for it (GH #2126). The panel mail
	// certificate is the real one for mail.<hostname>, so it beats the
	// placeholder.
	if d.IsPanelPrimary && fileReadable(panelMailCertPair[0]) && fileReadable(panelMailCertPair[1]) {
		return panelMailCertPair[0], panelMailCertPair[1], true, nil
	}
	return *cert.CertPath, *cert.KeyPath, true, nil
}

// keepDomainCertForMail reports whether the domain's own certificate should
// keep serving mail.<domain>: it is a real certificate (issued, renewing or an
// uploaded custom one) and its leaf names mail.<domain>, or it cannot be read.
func keepDomainCertForMail(status, certPath, domainName string) bool {
	switch status {
	case models.SSLStatusIssued, models.SSLStatusRenewing, models.SSLStatusCustom:
	default:
		return false
	}
	names, err := certDNSNames(certPath)
	if err != nil {
		return true
	}
	want := "mail." + strings.ToLower(domainName)
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// issuedMailCertPaths returns the fullchain + privkey of the domain's
// per-domain mail certificate (M6.6) while one is valid on disk: a certbot
// lineage directory with an expiry still ahead. The status is not the test —
// a renewal flips the row to issuing before the agent call and a failed one
// leaves it failed, yet the lineage keeps serving until it expires, and
// keying on "issued" would swap webmail to the placeholder and back on every
// renewal. Only a certificate the operator disabled is never used.
func (r *Reconciler) issuedMailCertPaths(ctx context.Context, domainID string) (string, string, bool, error) {
	if r.mailCerts == nil {
		return "", "", false, nil
	}
	row, err := r.mailCerts.GetByDomain(ctx, domainID)
	if errors.Is(err, repository.ErrNotFound) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if row == nil || row.Status == models.MailCertStatusDisabled || row.LineagePath == "" {
		return "", "", false, nil
	}
	if row.ExpiresAt == nil || !row.ExpiresAt.After(time.Now()) {
		return "", "", false, nil
	}
	return filepath.Join(row.LineagePath, "fullchain.pem"), filepath.Join(row.LineagePath, "privkey.pem"), true, nil
}
