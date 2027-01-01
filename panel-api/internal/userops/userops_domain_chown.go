package userops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ChownReconciler re-renders a domain after its owner — and thus its docroot and
// PHP pool binding — changed. Satisfied by *reconciler.Reconciler.
type ChownReconciler interface {
	Schedule(domainID string)
}

// ChownDeps carries the extra repos ChangeDomainOwner needs beyond the core Deps.
type ChownDeps struct {
	AppInstalls repository.ApplicationInstallRepository
	// PythonApps lists the domain's Python apps, which the change of owner
	// deletes (GH #2289), so their units can be stopped once it has. Optional:
	// nil leaves the units to the reconciler's sweep.
	PythonApps repository.PythonAppRepository
	Reconciler ChownReconciler
	// Mailboxes lets the change renew the domain's website-mail login: the
	// SendOnly relay row's sealed password is cleared so the next reconcile
	// issues a new one to the new owner. Optional: nil leaves it to the
	// agent's check when the new owner's file is written.
	Mailboxes repository.MailboxRepository
}

// ChangeDomainOwner reassigns a domain to a new tenant, moving its files into
// the new owner's home and re-owning them to the new uid (GH #1238). The files
// are the domain's whole folder, /home/<old>/domains/<name>, when the docroot
// is in it (GH #2541), else the docroot alone.
//
// The domain row is never deleted/recreated — domain_id survives, so tombstones,
// the SSL lineage, the DNS zone, and mailboxes all stay. Files move first (agent
// domain.reown), then the DB repoints owner + docroot; the running reconciler
// re-binds the PHP pool and re-renders the vhost under the new owner.
//
// v1 REFUSES a domain that has an app install: its config (e.g. WordPress
// wp-config) carries the OLD owner's database credentials, so handing the files
// to the new owner would leak a live cross-tenant credential. Detach or migrate
// the app + its database to the new owner first.
//
// What doesn't pass to the new owner is deleted with the change: the domain's
// Python apps, its Git repository settings and its Composer project folder
// setting. A Docker app of another account is unlinked from the domain and
// keeps running; a server-level one stays linked (see
// DomainRepository.TransferOwner).
func ChangeDomainOwner(ctx context.Context, d Deps, cd ChownDeps, domain *models.Domain, newOwner *models.User) (models.NginxRules, error) {
	if domain == nil || newOwner == nil {
		return nil, fmt.Errorf("chown: nil domain or new owner")
	}
	if newOwner.IsAdmin || newOwner.Username == nil || *newOwner.Username == "" {
		return nil, fmt.Errorf("chown: the new owner must be a tenant with a Linux username")
	}
	if newOwner.LinuxUID == nil {
		return nil, fmt.Errorf("chown: new owner %q has no linux_uid yet (account not fully provisioned)", *newOwner.Username)
	}
	if domain.UserID == newOwner.ID {
		return nil, fmt.Errorf("chown: %q is already owned by %q", domain.Name, *newOwner.Username)
	}
	if d.Users == nil || d.Domains == nil || d.Agent == nil {
		return nil, fmt.Errorf("chown: users, domains, and agent must be wired")
	}

	// Refuse when an app install is present (cross-tenant DB-credential leak).
	if cd.AppInstalls != nil {
		if inst, err := cd.AppInstalls.FindByDomainID(ctx, domain.ID); err == nil && inst != nil {
			return nil, fmt.Errorf("chown: %q has an app install (%s) whose config holds the current owner's database credentials — detach or migrate it to the new owner first", domain.Name, inst.AppType)
		}
	}

	// GH #2289: note the domain's Python apps now, to stop their units once
	// the change of owner has deleted them.
	var pyApps []*models.PythonApp
	if cd.PythonApps != nil {
		apps, err := cd.PythonApps.ListByDomain(ctx, domain.ID)
		if err != nil {
			return nil, fmt.Errorf("chown: could not list the Python apps of %q: %w", domain.Name, err)
		}
		pyApps = apps
	}

	// Resolve the old owner to derive the /home/<old>/ prefix embedded in the docroot.
	oldOwner, err := d.Users.FindByID(ctx, domain.UserID)
	if err != nil || oldOwner == nil || oldOwner.Username == nil || *oldOwner.Username == "" {
		return nil, fmt.Errorf("chown: could not resolve the current owner of %q: %w", domain.Name, err)
	}
	oldPrefix := "/home/" + *oldOwner.Username + "/"
	newPrefix := "/home/" + *newOwner.Username + "/"
	if !strings.HasPrefix(domain.DocRoot, oldPrefix) {
		return nil, fmt.Errorf("chown: docroot %q is not under the current owner's home %q — refusing (needs manual review)", domain.DocRoot, oldPrefix)
	}
	newDocRoot := newPrefix + strings.TrimPrefix(domain.DocRoot, oldPrefix)

	// What moves (GH #2541): the domain's whole folder when the docroot is in
	// it (see domainFolder), else the docroot alone (e.g. ~/public_html).
	moveFrom, moveTo := domain.DocRoot, newDocRoot
	if dir := domainFolder(*oldOwner.Username, domain.Name, domain.DocRoot); dir != "" {
		moveFrom, moveTo = dir, newPrefix+"domains/"+domain.Name
	}

	// Refuse when the move would carry another domain's site with it.
	other, err := siteInsideTree(ctx, d.Domains, domain.UserID, domain.ID, moveFrom)
	if err != nil {
		return nil, fmt.Errorf("chown: could not list the current owner's domains: %w", err)
	}
	if other != nil {
		return nil, fmt.Errorf("chown: the files of %q (%s) are inside %q, which moves with %q — move %q's document root out first", other.Name, other.DocRoot, moveFrom, domain.Name, other.Name)
	}

	// Refuse when an FTP/SFTP subaccount is homed in the tree that moves, as
	// a rename does: the account keeps its stored home path, which would point
	// at a folder that is gone.
	if d.FtpAccounts != nil {
		accts, aerr := d.FtpAccounts.ListByUserID(ctx, domain.UserID)
		if aerr != nil {
			return nil, fmt.Errorf("chown: could not check FTP subaccounts of %q: %w", domain.Name, aerr)
		}
		var blocking []string
		for _, a := range accts {
			if models.PathUnder(a.HomePath, moveFrom) {
				blocking = append(blocking, a.Username)
			}
		}
		if len(blocking) > 0 {
			return nil, fmt.Errorf("chown: %q has FTP/SFTP subaccount(s) homed in its files (%s) — delete them or move their home outside %q first", domain.Name, strings.Join(blocking, ", "), moveFrom)
		}
	}

	// Move + re-own the tree on the box.
	reownParams := map[string]any{
		"old_doc_root": moveFrom,
		"new_doc_root": moveTo,
		"new_uid":      int(*newOwner.LinuxUID),
	}
	// From the move on, a dropped request must not stop the work half way:
	// every later call ignores the caller's cancellation. Each agent call keeps
	// its own timeout.
	octx := context.WithoutCancel(ctx)
	if _, err := d.Agent.Call(octx, "domain.reown", reownParams); err != nil {
		return nil, fmt.Errorf("chown: agent domain.reown failed: %w", err)
	}

	// Repoint the DB. When it fails, put the files back so they match the row.
	move := repository.AliasMove{From: moveFrom, To: moveTo, NewHome: newPrefix}
	removed, err := d.Domains.TransferOwner(octx, domain.ID, newOwner.ID, newDocRoot, move)
	if err != nil {
		if oldOwner.LinuxUID == nil {
			return nil, fmt.Errorf("chown: persist new owner (the files were NOT moved back: the current owner has no linux_uid; they are at %q and need a manual move back to %q): %w", moveTo, moveFrom, err)
		}
		if _, rerr := d.Agent.Call(octx, "domain.reown", map[string]any{
			"old_doc_root": moveTo,
			"new_doc_root": moveFrom,
			"new_uid":      int(*oldOwner.LinuxUID),
		}); rerr != nil {
			if d.Log != nil {
				d.Log.ErrorContext(octx, "chown rollback: moving the files back failed — manual move needed",
					"domain", domain.Name, "files_at", moveTo, "expected_at", moveFrom, "err", rerr)
			}
			return nil, fmt.Errorf("chown: persist new owner (the files were NOT moved back: %v; they are at %q and need a manual move back to %q): %w", rerr, moveTo, moveFrom, err)
		}
		return nil, fmt.Errorf("chown: persist new owner (the files were moved back to %q): %w", moveFrom, err)
	}

	for _, rule := range removed {
		slog.Warn("rule removed on domain owner change", "domain_id", domain.ID, "type", rule.Type, "path", rule.Path, "target", rule.Target)
	}

	// The apps' rows went with the owner change, so no apply writes their
	// units back. Stop them now instead of leaving the old owner's process
	// running until the reconciler's sweep: its app folder may be in the
	// tree that just moved.
	for _, app := range pyApps {
		if _, err := d.Agent.Call(octx, "app.python.remove", map[string]any{"app_id": app.ID}); err != nil && d.Log != nil {
			d.Log.WarnContext(octx, "chown: removing a Python app's unit failed — the reconciler removes it later", "app_id", app.ID, "err", err)
		}
	}

	renewWebsiteMailLogin(ctx, d, cd, domain.Name, *oldOwner.Username)

	if cd.Reconciler != nil {
		cd.Reconciler.Schedule(domain.ID)
	}
	domain.UserID = newOwner.ID
	domain.DocRoot = newDocRoot
	return removed, nil
}

// renewWebsiteMailLogin retires the old owner's website-mail login after the
// domain changed hands: their cred file is removed and the SendOnly relay
// mailbox loses its sealed password, which makes the next reconcile issue a
// new one to the new owner. Best effort: the agent's check when the new
// owner's file is written covers a step that failed here. Only SendOnly relay
// rows are touched, never a human mailbox.
func renewWebsiteMailLogin(ctx context.Context, d Deps, cd ChownDeps, domainName, oldUsername string) {
	warn := func(msg string, err error) {
		if d.Log != nil {
			d.Log.WarnContext(ctx, "chown: "+msg, "domain", domainName, "err", err)
		}
	}
	if _, err := d.Agent.Call(ctx, "sendmail.cred.remove", map[string]any{"username": oldUsername, "domain": domainName}); err != nil {
		warn("removing the old owner's website-mail login failed — it is removed when the new owner's is written", err)
	}
	if cd.Mailboxes == nil {
		return
	}
	for _, localPart := range []string{"noreply", "jabali-noreply"} {
		mb, err := cd.Mailboxes.FindByEmail(ctx, localPart+"@"+domainName)
		if err != nil {
			if !errors.Is(err, repository.ErrNotFound) {
				warn("looking up the website-mail mailbox failed", err)
			}
			continue
		}
		if mb == nil || !mb.SendOnly {
			continue
		}
		if err := cd.Mailboxes.UpdatePasswordHashAndEnc(ctx, mb.ID, mb.PasswordHash, nil); err != nil {
			warn("clearing the website-mail password failed — it is renewed when the new owner's login is written", err)
		}
	}
}
