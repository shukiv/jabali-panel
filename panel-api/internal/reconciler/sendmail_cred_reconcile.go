package reconciler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/mailboxops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// reconcileSendmailCreds (JAB-230) converges the PHP mail() relay identities:
// every active domain gets a noreply@<domain> SendOnly mailbox (auth-only,
// never receives or stores — GH #371) plus a credential file on the agent
// side that the jabali-sendmail shim reads. Runs per-tick and idempotent, so
// it doubles as the fleet backfill: existing boxes converge on their first
// reconcile after `jabali update`, with no one-shot migration tool.
//
// EmailEnabled is deliberately NOT checked (user decision 2026-08-07): a
// domain with external MX still needs its WordPress forms to send, and a
// send-only principal requires no MX/DNS. The UI/CLI guard against creating
// REGULAR mailboxes on such domains stays where it is.
//
// Steady state is one in-memory fingerprint check per domain per tick; the
// map resets on restart, making the first tick a cheap re-ensure sweep
// (agent call is a content-compare noop). A failed domain stays out of the
// map and retries next tick.
const sendmailRelayLocalPart = "noreply"

func (r *Reconciler) reconcileSendmailCreds(ctx context.Context) {
	if r.domains == nil || r.users == nil || r.agent == nil || r.mailboxes == nil || r.serverSettings == nil || r.sendmailSSOKey == nil || r.packages == nil {
		return
	}
	sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
	srv, err := r.settingsGet(sctx)
	scancel()
	if err != nil || srv == nil || srv.Hostname == "" {
		return
	}
	// GH #1417: the noreply@ relay mailbox is a mail-module artifact. When the
	// mail module is disabled there is no Stalwart to authenticate against, and
	// the mailbox only causes confusion — it surfaces under Email in Disk Usage
	// and links to a mailbox page the tenant can't reach. Skip creating it so a
	// mail-less install grows no system mailboxes.
	if !srv.MailEnabled {
		return
	}
	// JAB-390: resolve through EffectiveMailHostname so a (future,
	// settable) mail_hostname override repoints the relay identity from one
	// place. Unset (its only state in this slice) → mail.<hostname>.
	mailHost := models.EffectiveMailHostname(srv.MailHostname, srv.Hostname)

	domains, _, err := r.domains.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("sendmail-cred: list domains failed", "error", err)
		return
	}

	r.sendmailMu.Lock()
	if r.sendmailDone == nil {
		r.sendmailDone = make(map[string]string)
	}
	r.sendmailMu.Unlock()

	// GH #2056: which packages let their sites send email. Unreadable →
	// change nothing this tick.
	pkgs, _, err := r.packages.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("sendmail-cred: list packages failed", "error", err)
		return
	}
	pkgSends := make(map[string]bool, len(pkgs))
	for _, p := range pkgs {
		pkgSends[p.ID] = p.WebsiteSendsEmail
	}

	// Username and owner caches — many domains share an owner.
	usernames := make(map[string]string)
	owners := make(map[string]*models.User)

	for i := range domains {
		d := &domains[i]
		// GH #1816: no noreply@ relay identity for an unproven name — it
		// would let the tenant's site send mail as that name from this server.
		if ownershipPending(d) {
			if err := r.retireSendmailCred(ctx, d, usernames); err != nil {
				r.log.Warn("sendmail-cred: retire for pending domain failed", "domain", d.Name, "error", err)
			}
			continue
		}
		// GH #2056: nor for a site whose package doesn't let it send email.
		allowed, err := r.sendmailPackageAllows(ctx, d, owners, pkgSends)
		if err != nil {
			r.log.Warn("sendmail-cred: owner lookup failed", "domain", d.Name, "error", err)
			continue
		}
		if !allowed {
			if err := r.retireSendmailCred(ctx, d, usernames); err != nil {
				r.log.Warn("sendmail-cred: retire for a package without website mail failed", "domain", d.Name, "error", err)
			}
			continue
		}
		if err := r.ensureSendmailCred(ctx, d, mailHost, usernames); err != nil {
			r.log.Warn("sendmail-cred: converge failed", "domain", d.Name, "error", err)
		}
	}
}

func (r *Reconciler) ensureSendmailCred(ctx context.Context, d *models.Domain, mailHost string, usernames map[string]string) error {
	// The owner is part of the fingerprint, so a changed owner is noticed on
	// the next pass without a panel restart.
	username, ok, err := r.sendmailOwner(ctx, d, usernames)
	if err != nil {
		return err
	}
	fingerprintWant := sendmailFingerprint(d.Name, mailHost, username)
	r.sendmailMu.Lock()
	done := r.sendmailDone[d.ID]
	r.sendmailMu.Unlock()
	if done == fingerprintWant {
		return nil
	}

	if !ok {
		r.sendmailMu.Lock()
		r.sendmailDone[d.ID] = fingerprintWant
		r.sendmailMu.Unlock()
		return nil
	}

	email, password, err := r.ensureRelayMailbox(ctx, d)
	if err != nil {
		return err
	}
	if email == "" {
		// Both candidate local parts are taken by human mailboxes (migrated
		// accounts often ship a real noreply@). Never touch those — the shim
		// falls back to the user's default.cred from another domain. Cache as
		// done so this warns once per boot, not every tick; a panel restart
		// (daily fleet auto-update at the latest) re-evaluates.
		r.log.Warn("sendmail-cred: no free relay local part — leaving human mailboxes untouched",
			"domain", d.Name, "tried", sendmailRelayLocalPart+", "+sendmailRelayFallbackLocalPart)
		r.sendmailMu.Lock()
		r.sendmailDone[d.ID] = fingerprintWant
		r.sendmailMu.Unlock()
		return nil
	}

	removedOther, err := r.callCredEnsure(ctx, username, d.Name, email, password, mailHost)
	if err != nil {
		// A DB username with no OS account is a permanent condition from
		// this loop's perspective — cache it (one warn per boot) instead of
		// retry-warning every tick. Anything else stays retryable.
		var ae *agent.AgentError
		if errors.As(err, &ae) && ae.Code == agent.CodeNotFound {
			r.log.Warn("sendmail-cred: owner has no OS user — skipping until restart", "domain", d.Name, "username", username)
			r.sendmailMu.Lock()
			r.sendmailDone[d.ID] = fingerprintWant
			r.sendmailMu.Unlock()
			return nil
		}
		return fmt.Errorf("agent cred ensure: %w", err)
	}

	if removedOther {
		// The domain changed owner and the agent removed the previous
		// owner's cred file, so the password it held must stop working: renew
		// it (mail server first), then hand the new one to the new owner.
		if err := r.renewRelayPasswordAfterOwnerChange(ctx, d, username, email, mailHost); err != nil {
			return err
		}
	}

	r.sendmailMu.Lock()
	r.sendmailDone[d.ID] = fingerprintWant
	r.sendmailMu.Unlock()
	return nil
}

// callCredEnsure runs sendmail.cred.ensure and reports whether the agent
// removed another owner's cred file for the domain.
func (r *Reconciler) callCredEnsure(ctx context.Context, username, domain, email, password, mailHost string) (bool, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := r.agent.Call(cctx, "sendmail.cred.ensure", map[string]any{
		"username": username,
		"domain":   domain,
		"email":    email, // may be the jabali-noreply@ fallback — must match the mailbox row
		"password": password,
		"host":     mailHost,
	})
	if err != nil {
		return false, err
	}
	var resp struct {
		RemovedOther bool `json:"removed_other"`
	}
	_ = json.Unmarshal(raw, &resp)
	return resp.RemovedOther, nil
}

// renewRelayPasswordAfterOwnerChange gives the relay mailbox a new password
// and writes it for the current owner. If the renewal fails, the owner's cred
// file (which held the previous password) is removed again and the sealed
// password is cleared, so the next pass renews before it writes anything.
func (r *Reconciler) renewRelayPasswordAfterOwnerChange(ctx context.Context, d *models.Domain, username, email, mailHost string) error {
	mb, err := r.mailboxes.FindByEmail(ctx, email)
	if err == nil && mb != nil && mb.SendOnly {
		var password string
		if password, err = r.rotateRelayPassword(ctx, mb, email); err == nil {
			if _, err = r.callCredEnsure(ctx, username, d.Name, email, password, mailHost); err != nil {
				return fmt.Errorf("agent cred ensure after rotate: %w", err)
			}
			return nil
		}
	} else if err == nil {
		return nil // not a relay row: nothing of ours to renew
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, _ = r.agent.Call(cctx, "sendmail.cred.remove", map[string]any{"username": username, "domain": d.Name})
	cancel()
	if mb != nil && mb.SendOnly {
		_ = r.mailboxes.UpdatePasswordHashAndEnc(ctx, mb.ID, mb.PasswordHash, nil)
	}
	return fmt.Errorf("renew relay password after owner change: %w", err)
}

// sendmailPackageAllows reports whether d's owner may send website mail
// (GH #2056): their hosting package has "Website sends email" on. A user with
// no package (or one pointing at a package that no longer exists) keeps
// sending through the local mail server: only the smarthost is a privileged
// feature (GH #282).
func (r *Reconciler) sendmailPackageAllows(ctx context.Context, d *models.Domain, owners map[string]*models.User, pkgSends map[string]bool) (bool, error) {
	u, ok := owners[d.UserID]
	if !ok {
		found, err := r.users.FindByID(ctx, d.UserID)
		if err != nil {
			return false, err
		}
		u = found
		owners[d.UserID] = u
	}
	if u.PackageID == nil || *u.PackageID == "" {
		return true, nil
	}
	sends, known := pkgSends[*u.PackageID]
	return !known || sends, nil
}

// sendmailOwner resolves the Linux username whose PHP uses d's cred file.
// ok is false for an owner that runs no tenant PHP: admins (incl. the
// panel-primary domain's synthesized user_<ulid> row) and rows without a
// Linux account — same skip set ReconcilePHPPools uses. Without the IsAdmin
// check the panel hostname's owner passes the empty-check but fails the OS
// user.Lookup agent-side, warn-looping every tick (seen on the testserver
// E2E).
func (r *Reconciler) sendmailOwner(ctx context.Context, d *models.Domain, usernames map[string]string) (string, bool, error) {
	if username, ok := usernames[d.UserID]; ok {
		return username, true, nil
	}
	u, err := r.users.FindByID(ctx, d.UserID)
	if err != nil {
		return "", false, fmt.Errorf("owner lookup: %w", err)
	}
	if u.Username == nil || *u.Username == "" || u.IsAdmin {
		return "", false, nil
	}
	usernames[d.UserID] = *u.Username
	return *u.Username, true, nil
}

// sendmailRetiredFingerprint marks a pending domain whose relay identity has
// been retired this process lifetime. It can never equal a
// sendmailFingerprint (hex), so verifying the domain re-runs the ensure.
const sendmailRetiredFingerprint = "retired"

// retireSendmailCred converges a pending domain (GH #1816) to "no relay
// identity": the cred file is removed, and a panel-created relay mailbox gets
// a fresh password the tenant never saw — the old one sat in a file the
// tenant's PHP could read, so without the rotation a revoked domain's tenant
// could still authenticate as noreply@<name> and send as it. A domain that
// never had one (never verified) costs a lookup once per boot. Verifying the
// domain again hands the new sealed password to a new cred file.
func (r *Reconciler) retireSendmailCred(ctx context.Context, d *models.Domain, usernames map[string]string) error {
	r.sendmailMu.Lock()
	done := r.sendmailDone[d.ID]
	r.sendmailMu.Unlock()
	if done == sendmailRetiredFingerprint {
		return nil
	}

	username, ok, err := r.sendmailOwner(ctx, d, usernames)
	if err != nil {
		return err
	}
	if ok {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := r.agent.Call(cctx, "sendmail.cred.remove", map[string]any{
			"username": username,
			"domain":   d.Name,
		})
		cancel()
		if err != nil {
			return fmt.Errorf("agent cred remove: %w", err)
		}
	}

	for _, localPart := range []string{sendmailRelayLocalPart, sendmailRelayFallbackLocalPart} {
		email := localPart + "@" + d.Name
		mb, err := r.mailboxes.FindByEmail(ctx, email)
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return fmt.Errorf("find %s: %w", email, err)
		}
		if mb == nil || !mb.SendOnly {
			continue // none, or a human mailbox — never touched here
		}
		if _, err := r.rotateRelayPassword(ctx, mb, email); err != nil {
			return err
		}
	}

	r.sendmailMu.Lock()
	r.sendmailDone[d.ID] = sendmailRetiredFingerprint
	r.sendmailMu.Unlock()
	return nil
}

// sendmailRelayFallbackLocalPart is tried when a HUMAN mailbox already owns
// noreply@<domain> (migrated accounts ship those routinely).
const sendmailRelayFallbackLocalPart = "jabali-noreply"

// ensureRelayMailbox returns (email, plaintext password) for the domain's
// relay identity, creating a SendOnly mailbox or rotating a panel-created row
// whose sealed plaintext is missing/unreadable.
//
// It NEVER touches a mailbox with SendOnly=false: those are human accounts
// (a migrated noreply@ arrives with an imported hash and PasswordEnc=NULL —
// rotating it would silently break the owner's IMAP/webmail login fleet-wide).
// Both candidates taken by humans → ("", "", nil): the caller skips the
// domain and the shim's default.cred fallback covers it.
func (r *Reconciler) ensureRelayMailbox(ctx context.Context, d *models.Domain) (string, string, error) {
	for _, localPart := range []string{sendmailRelayLocalPart, sendmailRelayFallbackLocalPart} {
		email := localPart + "@" + d.Name
		mb, err := r.mailboxes.FindByEmail(ctx, email)
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return "", "", fmt.Errorf("find %s: %w", email, err)
		}

		if mb == nil {
			password, cerr := r.createRelayMailbox(ctx, d, localPart, email)
			if cerr != nil {
				return "", "", cerr
			}
			return email, password, nil
		}

		if !mb.SendOnly {
			continue // human mailbox — hands off, try the fallback name
		}

		if len(mb.PasswordEnc) > 0 {
			plain, oerr := r.sendmailSSOKey.Open(mb.PasswordEnc)
			if oerr == nil {
				return email, string(plain), nil
			}
			// Sealed under a rotated key — fall through to a password rotate.
		}

		// Panel-created row without a recoverable plaintext: rotate.
		password, rerr := r.rotateRelayPassword(ctx, mb, email)
		if rerr != nil {
			return "", "", rerr
		}
		return email, password, nil
	}
	return "", "", nil
}

// rotateRelayPassword gives a relay mailbox a fresh password (hash + sealed
// plaintext) and returns it.
func (r *Reconciler) rotateRelayPassword(ctx context.Context, mb *models.Mailbox, email string) (string, error) {
	password := ids.NewSecret()
	hash, herr := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if herr != nil {
		return "", fmt.Errorf("hash: %w", herr)
	}
	enc, serr := r.sendmailSSOKey.Seal([]byte(password))
	if serr != nil {
		return "", fmt.Errorf("seal: %w", serr)
	}
	if uerr := r.mailboxes.UpdatePasswordHashAndEnc(ctx, mb.ID, string(hash), enc); uerr != nil {
		return "", fmt.Errorf("rotate %s: %w", email, uerr)
	}
	// Invalidate Stalwart's auth cache for the principal (best-effort).
	nctx, ncancel := context.WithTimeout(ctx, 10*time.Second)
	_, _ = r.agent.Call(nctx, "mailbox.set_password", map[string]any{"id": mb.ID, "email": email})
	ncancel()
	return password, nil
}

func (r *Reconciler) createRelayMailbox(ctx context.Context, d *models.Domain, localPart, email string) (string, error) {
	// JAB-291: the sendmail relay is an infrastructure principal — mint it via
	// the shared Mailbox Lifecycle's explicit system entry point (System=true,
	// SendOnly=true, sealed envelope) rather than hand-assembling the row here.
	// Stalwart JMAP-registry registration stays best-effort (ADR-0045: DB is
	// authoritative), passed as the notify hook.
	notify := func(nctx context.Context, cmd string, params any) {
		ncctx, ncancel := context.WithTimeout(nctx, 10*time.Second)
		defer ncancel()
		_, _ = r.agent.Call(ncctx, cmd, params)
	}
	_, password, err := mailboxops.CreateSystem(ctx,
		mailboxops.Deps{Mailboxes: r.mailboxes, SSOKey: r.sendmailSSOKey, Addresses: r.mailAddressReleaser()},
		mailboxops.SystemCreateInput{
			Domain:      d,
			LocalPart:   localPart,
			DisplayName: d.Name + " (system sender)",
			QuotaBytes:  16 * 1024 * 1024,
		}, notify)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", email, err)
	}
	return password, nil
}

// sendmailFingerprint keys the done-cache on the inputs that would change
// the cred file. Password changes always pass through this reconciler
// itself, which clears the entry by writing a new fingerprint check path
// (rotate happens before the fingerprint is stored).
func sendmailFingerprint(domain, host, username string) string {
	sum := sha256.Sum256([]byte(domain + "\x00" + host + "\x00" + username))
	return hex.EncodeToString(sum[:8])
}

// WithSendmailCreds wires the JAB-230 relay-credential convergence: the
// mailbox repo backs the noreply@ SendOnly principals and key seals their
// plaintext (same /etc/jabali-panel/sso.key envelope the webmail SSO uses).
// Both nil-safe: missing either disables the loop.
func (r *Reconciler) WithSendmailCreds(mailboxes repository.MailboxRepository, key *ssokey.Key) *Reconciler {
	r.mailboxes = mailboxes
	r.sendmailSSOKey = key
	return r
}
