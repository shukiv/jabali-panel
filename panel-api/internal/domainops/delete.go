package domainops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Delete is the domain lifecycle module's one delete entrypoint (JAB-279).
// The REST delete door, `jabali domain delete`, and the user-delete cascade
// (which the billing cancel also runs) are adapters: each resolves and
// authorizes the domain, then calls Delete and maps the error it returns. The
// reconciler's tombstone sweep retries a failed teardown through
// ExecuteTeardown.
//
// JAB-236 — deletion is durable. The panel row is the only handle, and every
// earlier delete path gave it up before the host-side teardown was safe: REST
// and the user cascade fired a goroutine that a panel restart silently lost,
// and the CLI dispatched nothing at all — deleted domains kept SERVING (live
// vhost, answering pdns zone, Stalwart accounts) with no retry handle left.
//
// So the tombstone (domain_teardowns) is written BEFORE the row delete and
// cleared only after the teardown verifiably succeeds. The reconciler retries
// pending tombstones every sweep. A delete-protected row must still refuse
// (the repository keeps the panel-primary row).
//
// Ordering matters twice over:
//   - Tombstone before row delete: a crash in between leaves a tombstone whose
//     live-row guard (the sweep checks FindByName) makes it a no-op.
//   - Stalwart purge INSIDE the teardown, after the row is gone: the purge
//     destroys live mailboxes, so it must never run for a delete the
//     repository then refuses (panel-primary protection).

// ErrDeleteDeps means Delete was called without a domain store — a wiring
// bug, not a policy result.
var ErrDeleteDeps = errors.New("domainops: delete dependencies are not wired")

// DomainDeleter is the slice of the domain repository Delete needs.
type DomainDeleter interface {
	Delete(ctx context.Context, id string) error
}

// PoolPender is the slice of the PHP pool repository Delete needs to re-render
// the owner's pools.
type PoolPender interface {
	ListByUserID(ctx context.Context, userID string) ([]models.PHPPool, error)
	SetStatus(ctx context.Context, id, status string, lastErr *string) error
}

// DeleteDeps wires Delete.
type DeleteDeps struct {
	AppSecSync func(ctx context.Context, name string) error
	// Domains deletes the row. Required.
	Domains DomainDeleter
	// Teardowns persists the JAB-236 tombstones. Nil keeps the pre-tombstone
	// behavior: the teardown is attempted once and not retried.
	Teardowns repository.DomainTeardownRepository
	// Ports releases the domain's reverse-proxy port. Nil skips the release;
	// a domain with no reservation is a no-op either way.
	Ports repository.PortAllocationRepository
	// Agent runs the host-side teardown. Nil fails the teardown, which leaves
	// the tombstone for the reconciler. Callers holding a concrete client
	// pointer must leave this nil when the pointer is nil.
	Agent agent.AgentInterface
	// Log records the failures a delete survives. Nil uses slog.Default().
	Log *slog.Logger
	// Pools and OwnerID re-render the owner's PHP pools once the row is gone,
	// so the deleted site's pool section and socket leave, and a worker cap
	// its dedicated master held returns to the account (GH #2680). Either
	// unset skips it. The user-delete cascade leaves them unset: the user's
	// pools go with the user.
	Pools   PoolPender
	OwnerID string
}

// Delete removes a domain durably. A row-delete error (including the
// panel-primary refusal) is returned unchanged, with NOTHING run host-side and
// no tombstone left behind. On success the row is gone; teardownPending
// reports whether the host-side teardown is still owed (the tombstone stays
// and the reconciler retries until it succeeds).
//
// async=true (REST, cascade) attempts the teardown in a detached goroutine so
// the caller returns at once — durability depends on the tombstone, not on
// that goroutine surviving. async=false (CLI) waits and reports the outcome.
func Delete(ctx context.Context, d DeleteDeps, domainID, domainName string, async bool) (teardownPending bool, err error) {
	if d.Domains == nil {
		return false, ErrDeleteDeps
	}
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	if d.Teardowns != nil {
		if err := d.Teardowns.Ensure(ctx, domainName); err != nil {
			return false, fmt.Errorf("create teardown tombstone: %w", err)
		}
	}
	if err := d.Domains.Delete(ctx, domainID); err != nil {
		// The delete was refused (panel-primary, FK, transient DB error): the
		// row remains the handle, so the tombstone must go — a stale tombstone
		// against a live row is a loaded gun for the sweep's live-row guard.
		if d.Teardowns != nil {
			_ = d.Teardowns.Delete(ctx, domainName)
		}
		return false, err
	}

	MarkOwnerPoolsPending(ctx, d.Pools, d.OwnerID, log, domainName)

	if async {
		go SyncAppSec(ctx, d.AppSecSync, log, "delete", domainName)
	} else {
		SyncAppSec(ctx, d.AppSecSync, log, "delete", domainName)
	}

	// GH #1175 / AC4: the row is gone, so free any reverse-proxy port it
	// reserved. The row was the port's last handle — port_allocations has no
	// foreign key to domains and nothing sweeps orphans — so the release runs
	// detached from the caller's cancellation and a failure is logged.
	if err := ReleaseReverseProxyPort(ctx, d.Ports, domainID); err != nil {
		log.Warn("domain delete: reverse-proxy port release failed — the port stays reserved",
			"domain", domainName, "domain_id", domainID, "err", err)
	}

	finish := func(ctx context.Context) bool {
		if terr := ExecuteTeardown(ctx, d.Agent, domainName); terr != nil {
			log.Warn("domain delete: host teardown failed — tombstone kept for reconciler retry",
				"domain", domainName, "err", terr)
			if d.Teardowns != nil {
				_ = d.Teardowns.MarkAttempt(ctx, domainName, terr.Error())
			}
			return false
		}
		if d.Teardowns != nil {
			_ = d.Teardowns.Delete(ctx, domainName)
		}
		return true
	}

	if async {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			finish(bgCtx)
		}()
		return true, nil // pending until the goroutine (or the sweep) clears it
	}
	return !finish(ctx), nil
}

// MarkOwnerPoolsPending flips the owner's live (active/ready) PHP pools to
// pending so the reconciler re-renders them from the domains left: call it when
// a site leaves its pool (domain delete, web-off). Pending and error pools
// are applied anyway. A failure is logged, not returned: the row is gone, and a
// stale section only waits for the pool's next apply (no vhost reaches it).
// shortcut: an apply already in flight can set the pool live again after this
// flip and keep the section until the next apply; a sweep-side check of the
// pool's sections would close that window.
func MarkOwnerPoolsPending(ctx context.Context, pools PoolPender, ownerID string, log *slog.Logger, domainName string) {
	if pools == nil || ownerID == "" {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	list, err := pools.ListByUserID(ctx, ownerID)
	if err != nil {
		log.Warn("list the owner's PHP pools failed — the site's pool section stays until the next pool apply",
			"domain", domainName, "user_id", ownerID, "err", err)
		return
	}
	for _, p := range list {
		if p.Status != "active" && p.Status != "ready" {
			continue
		}
		if err := pools.SetStatus(ctx, p.ID, "pending", nil); err != nil {
			log.Warn("mark PHP pool pending failed — the site's pool section stays until the next pool apply",
				"domain", domainName, "pool_id", p.ID, "err", err)
		}
	}
}

// teardownStep names one teardown step for error reporting.
type teardownStep struct {
	name string
	call func(ctx context.Context) error
}

// ExecuteTeardown runs the host-side teardown for a domain whose panel row is
// already gone: Stalwart account purge, nginx vhost removal (domain.delete also
// reaps the mail vhost, relay credential, and logs), the pdns zone and the
// box's recursor forward for the name. Every
// step is idempotent agent-side, so retries are safe. An error means the
// tombstone must stay for the reconciler to retry.
func ExecuteTeardown(ctx context.Context, ag agent.AgentInterface, name string) error {
	if ag == nil {
		return fmt.Errorf("domain teardown %s: no agent wired", name)
	}
	steps := []teardownStep{
		{"mail.domain.purge_accounts", func(ctx context.Context) error {
			err := PurgeDomainMail(ctx, ag, name)
			// GH #357: a box without the mail module has no Stalwart and no
			// accounts. Permanent, like the missing PowerDNS backend below —
			// without this the purge failed every retry and the steps after
			// it (the vhost, the zone) never ran.
			if MailServerNotInstalled(err) {
				return nil
			}
			return err
		}},
		{"domain.delete", func(ctx context.Context) error {
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			_, err := ag.Call(cctx, "domain.delete", map[string]string{"domain": name})
			return err
		}},
		{"dns.zone.delete", func(ctx context.Context) error {
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			_, err := ag.Call(cctx, "dns.zone.delete", map[string]string{"zone": name})
			// A box without the DNS module has no PowerDNS backend at all.
			// That is a permanent condition, not a transient failure — a
			// tombstone must not retry it forever.
			if err != nil && strings.Contains(err.Error(), "powerdns backend not available") {
				return nil
			}
			return err
		}},
		// The box's pdns-recursor forward (ADR-0047). The reconciler removes
		// it only for a site still on disk with no row, and the vhost is
		// gone by now, so without this step the forward outlived the zone:
		// the box itself could no longer resolve the deleted name. A missing
		// forwards file is a no-op on the agent. A name the recursor refuses
		// as invalid was never added, so there is nothing to remove.
		{"pdns.recursor_remove_zone", func(ctx context.Context) error {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, err := ag.Call(cctx, "pdns.recursor_remove_zone", map[string]string{"zone": name})
			var ae *agent.AgentError
			if errors.As(err, &ae) && ae.Code == agent.CodeInvalidArgument {
				return nil
			}
			return err
		}},
	}
	for _, s := range steps {
		if err := s.call(ctx); err != nil {
			return fmt.Errorf("domain teardown %s: %s: %w", name, s.name, err)
		}
	}
	return nil
}

// MailServerNotInstalled reports the agent's answer for a box without the
// mail module (GH #357): no Stalwart, so no accounts to purge. Only this exact
// answer counts: a missing token on a box that HAS Stalwart stays an error, so
// the old owner's mail is never left behind.
func MailServerNotInstalled(err error) bool {
	var ae *agent.AgentError
	return errors.As(err, &ae) && ae.Code == agent.CodeFailedPrecondition && ae.Message == agentwire.MsgMailServerNotInstalled
}

// PurgeDomainMail destroys EVERY Stalwart registry account under a domain. It
// is the first teardown step, so it runs only once the row delete has
// succeeded.
//
// Purge BY DOMAIN, not per panel mailbox row: a row-driven loop skips orphans
// (a migration that pushed mail to Stalwart without a matching row, or a failed
// prior delete that removed the row but not the account). Before this, a
// re-migrated address collided with the orphan:
// {"type":"primaryKeyViolation","properties":["email"]}.
//
// remove_domain: this runs only when the domain itself is being deleted, so
// the agent also destroys the domain's DKIM signatures and the Stalwart
// domain. Left behind, the domain kept the old owner's catch-all address and
// DKIM key for whoever adds the same name next. (The mail-only purge in
// api/domain_mail_purge.go calls the agent without it: the web domain stays
// and re-enabling mail reuses the Stalwart domain.)
//
// A nil agent or empty domain is a no-op.
func PurgeDomainMail(ctx context.Context, ag agent.AgentInterface, domain string) error {
	if ag == nil || domain == "" {
		return nil
	}
	mctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err := ag.Call(mctx, "mail.domain.purge_accounts", map[string]any{
		"domain":        domain,
		"remove_domain": true,
	})
	return err
}
