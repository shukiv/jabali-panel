package userops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ctxAgent wraps drAgent: it records the context error each call saw, and runs
// afterReown once the first domain.reown has returned.
type ctxAgent struct {
	*drAgent
	afterReown func()
	ctxErrs    map[string][]error
}

func (a *ctxAgent) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if a.ctxErrs == nil {
		a.ctxErrs = map[string][]error{}
	}
	a.ctxErrs[method] = append(a.ctxErrs[method], ctx.Err())
	raw, err := a.drAgent.Call(ctx, method, params)
	if method == "domain.reown" && a.afterReown != nil {
		f := a.afterReown
		a.afterReown = nil
		f()
	}
	return raw, err
}

// ctxDomains records the context error Rename saw.
type ctxDomains struct {
	repository.DomainRepository
	renameCtxErr error
}

func (c *ctxDomains) Rename(ctx context.Context, id, name, docRoot string) error {
	c.renameCtxErr = ctx.Err()
	return c.DomainRepository.Rename(ctx, id, name, docRoot)
}

// reowns returns the domain.reown calls an agent fake received, in order.
func reowns(t *testing.T, ag *drAgent, rec *drRecorder) int {
	t.Helper()
	n := 0
	for _, e := range rec.events {
		if e == "agent.domain.reown" {
			n++
		}
	}
	return n
}

// Test 1: the real mail rename fails after the files moved -> files move back.
func TestRenameDomain_MailRenameFailureMovesFilesBack(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
	ag.mailRealErr = errors.New("stalwart down mid-run")
	orig := ag

	_, err := RenameDomain(context.Background(), d, &drSched{}, dom, "new.com")
	if got := drCodeOf(t, err); got != "mail_rename_failed" {
		t.Fatalf("code = %q, want mail_rename_failed", got)
	}
	if n := reowns(t, orig, rec); n != 2 {
		t.Fatalf("domain.reown calls = %d, want 2 (move + move back); events %v", n, rec.events)
	}
	back := orig.reownLast
	if back["old_doc_root"] != "/home/u1/public_html/new.com" || back["new_doc_root"] != "/home/u1/public_html/old.com" || back["new_uid"] != 1001 {
		t.Fatalf("move back params = %v", back)
	}
	for _, e := range rec.events {
		if e == "db.rename" {
			t.Fatalf("row must not be renamed, events %v", rec.events)
		}
	}
	if len(orig.mailRenameCalls) != 3 { // dry run, the failed call, the reverse
		t.Fatalf("mail calls = %v", orig.mailRenameCalls)
	}
}

// Test 2: mail renamed, row rename fails -> mail back, then files back.
func TestRenameDomain_PersistFailureUndoesMailAndMovesFilesBack(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
	ag.mailRealStatus = "renamed"
	d.Domains.(*drDomains).renameErr = errors.New("db down")

	_, err := RenameDomain(context.Background(), d, &drSched{}, dom, "new.com")
	if got := drCodeOf(t, err); got != "persist_failed" {
		t.Fatalf("code = %q, want persist_failed", got)
	}
	assertEvents(t, rec.events, []string{
		evDryMail, "agent.domain.reown", evDryMail, // forward
		evDryMail, "agent.domain.reown", // mail back, then files back
	})
	if len(ag.mailRenameCalls) != 3 {
		t.Fatalf("mail calls = %v", ag.mailRenameCalls)
	}
	back := ag.mailRenameCalls[2]
	if back["old"] != "new.com" || back["new"] != "old.com" {
		t.Fatalf("mail back params = %v", back)
	}
	if ag.reownLast["old_doc_root"] != "/home/u1/public_html/new.com" || ag.reownLast["new_doc_root"] != "/home/u1/public_html/old.com" {
		t.Fatalf("move back params = %v", ag.reownLast)
	}
}

// Test 3: a cancelled request after the move does not stop the rename.
func TestRenameDomain_CancelledRequestAfterMoveStillCompletes(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
	ctx, cancel := context.WithCancel(context.Background())
	cag := &ctxAgent{drAgent: ag, afterReown: cancel}
	cdom := &ctxDomains{DomainRepository: d.Domains}
	d.Agent = cag
	d.Domains = cdom

	if _, err := RenameDomain(ctx, d, &drSched{}, dom, "new.com"); err != nil {
		t.Fatalf("rename must complete, got %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("test bug: the caller's context was not cancelled")
	}
	if cdom.renameCtxErr != nil {
		t.Fatalf("Domains.Rename got a cancelled context: %v", cdom.renameCtxErr)
	}
	for i, e := range cag.ctxErrs["mail.domain.rename"][1:] { // [0] is the dry run before the move
		if e != nil {
			t.Fatalf("mail.domain.rename call %d got a cancelled context: %v", i+1, e)
		}
	}
	if dom.Name != "new.com" {
		t.Fatalf("domain not renamed: %q", dom.Name)
	}
}

// Test 5: the move back fails -> original code, message names the new path.
func TestRenameDomain_MoveBackFailureKeepsCodeAndNamesPath(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
	d.Domains.(*drDomains).renameErr = errors.New("db down")
	// First domain.reown succeeds, the move back fails.
	d.Agent = &failSecondReown{drAgent: ag}

	_, err := RenameDomain(context.Background(), d, &drSched{}, dom, "new.com")
	if got := drCodeOf(t, err); got != "persist_failed" {
		t.Fatalf("code = %q, want persist_failed", got)
	}
	msg := err.Error()
	if !strings.Contains(msg, "/home/u1/public_html/new.com") || !strings.Contains(msg, "manual move back") {
		t.Fatalf("message must name the new path and a manual move back: %q", msg)
	}
}

type failSecondReown struct {
	*drAgent
	n int
}

func (a *failSecondReown) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := a.drAgent.Call(ctx, method, params)
	if method == "domain.reown" {
		a.n++
		if a.n == 2 {
			return nil, errors.New("disk gone")
		}
	}
	return raw, err
}

// Test 6 (rename): the success path makes no reverse call.
func TestRenameDomain_SuccessMakesNoReverseCall(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
	ag.mailRealStatus = "renamed"
	if _, err := RenameDomain(context.Background(), d, &drSched{}, dom, "new.com"); err != nil {
		t.Fatal(err)
	}
	if n := reowns(t, ag, rec); n != 1 {
		t.Fatalf("domain.reown calls = %d, want 1", n)
	}
	if len(ag.mailRenameCalls) != 2 {
		t.Fatalf("mail calls = %d, want 2 (dry run + real)", len(ag.mailRenameCalls))
	}
}

// failTransfer makes TransferOwner fail and records the context it saw.
type failTransfer struct {
	*chownDomains
	err    error
	ctxErr error
}

func (f *failTransfer) TransferOwner(ctx context.Context, id, u, dr string, move repository.AliasMove) (models.NginxRules, error) {
	f.ctxErr = ctx.Err()
	return nil, f.err
}

// Test 4: TransferOwner fails -> files move back under the old owner's uid.
func TestChangeDomainOwner_TransferFailureMovesFilesBack(t *testing.T) {
	d, cd, domain, newOwner, doms, ag := chownFixture()
	ft := &failTransfer{chownDomains: doms, err: errors.New("db down")}
	d.Domains = ft
	var reowns []map[string]any
	d.Agent = &recordReowns{chownAgent: ag, reowns: &reowns}

	_, err := ChangeDomainOwner(context.Background(), d, cd, domain, newOwner)
	if err == nil || !strings.Contains(err.Error(), "moved back") || strings.Contains(err.Error(), "re-run") {
		t.Fatalf("error must say the files were moved back: %v", err)
	}
	if !errors.Is(err, ft.err) {
		t.Fatalf("original error must be wrapped: %v", err)
	}
	if len(reowns) != 2 {
		t.Fatalf("domain.reown calls = %d, want 2", len(reowns))
	}
	fwd, back := reowns[0], reowns[1]
	if back["old_doc_root"] != fwd["new_doc_root"] || back["new_doc_root"] != fwd["old_doc_root"] || back["new_uid"] != 1001 || fwd["new_uid"] != 1002 {
		t.Fatalf("forward %v, back %v", fwd, back)
	}
}

type recordReowns struct {
	*chownAgent
	reowns *[]map[string]any
}

func (a *recordReowns) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if method == "domain.reown" {
		*a.reowns = append(*a.reowns, params.(map[string]any))
	}
	return a.chownAgent.Call(ctx, method, params)
}

// A cancelled request after the move still reaches TransferOwner with a live context.
func TestChangeDomainOwner_CancelledRequestAfterMoveStillCompletes(t *testing.T) {
	d, cd, domain, newOwner, doms, ag := chownFixture()
	ft := &failTransfer{chownDomains: doms}
	d.Domains = ft
	ctx, cancel := context.WithCancel(context.Background())
	d.Agent = &cancelAfterReown{chownAgent: ag, cancel: cancel}

	if _, err := ChangeDomainOwner(ctx, d, cd, domain, newOwner); err != nil {
		t.Fatalf("change must complete: %v", err)
	}
	if ft.ctxErr != nil {
		t.Fatalf("TransferOwner got a cancelled context: %v", ft.ctxErr)
	}
}

type cancelAfterReown struct {
	*chownAgent
	cancel func()
}

func (a *cancelAfterReown) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := a.chownAgent.Call(ctx, method, params)
	if method == "domain.reown" {
		a.cancel()
	}
	return raw, err
}

// Nested layout: the move back prunes the new wrapper; the default layout
// sends no prune_empty_dir.
func TestRenameDomain_MoveBackPrunesNewWrapperOnlyInNestedLayout(t *testing.T) {
	for _, tc := range []struct{ docRoot, wantPrune string }{
		{"/home/u1/domains/old.com/public_html", "/home/u1/domains/new.com"},
		{"/home/u1/public_html/old.com", ""},
	} {
		rec := &drRecorder{}
		dom := drWebDomain()
		dom.DocRoot = tc.docRoot
		d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
		d.Domains.(*drDomains).renameErr = errors.New("db down")

		if _, err := RenameDomain(context.Background(), d, &drSched{}, dom, "new.com"); err == nil {
			t.Fatal("expected an error")
		}
		got, has := ag.reownLast["prune_empty_dir"]
		if tc.wantPrune == "" && has {
			t.Fatalf("%s: default layout must send no prune_empty_dir, got %v", tc.docRoot, got)
		}
		if tc.wantPrune != "" && got != tc.wantPrune {
			t.Fatalf("%s: prune_empty_dir = %v, want %s", tc.docRoot, got, tc.wantPrune)
		}
	}
}

// A mail-rename ERROR may have renamed the domain anyway: the reverse mail
// call runs before the reverse reown. A conflict status renamed nothing: no
// reverse mail call.
func TestRenameDomain_MailErrorReversesMailBeforeFiles(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
	ag.mailRealErr = errors.New("timed out")

	if _, err := RenameDomain(context.Background(), d, &drSched{}, dom, "new.com"); err == nil {
		t.Fatal("expected an error")
	}
	assertEvents(t, rec.events, []string{
		evDryMail, "agent.domain.reown", evDryMail, // forward; the real call errored
		evDryMail, "agent.domain.reown", // reverse mail, then reverse reown
	})
	rev := ag.mailRenameCalls[len(ag.mailRenameCalls)-1]
	if rev["old"] != "new.com" || rev["new"] != "old.com" {
		t.Fatalf("reverse mail params = %v", rev)
	}
}

func TestRenameDomain_MailConflictMakesNoReverseMailCall(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, ag, _ := drNewDeps(rec, dom, drHappyOwner())
	ag.mailRealStatus = "conflict"

	if _, err := RenameDomain(context.Background(), d, &drSched{}, dom, "new.com"); err == nil {
		t.Fatal("expected an error")
	}
	if len(ag.mailRenameCalls) != 2 { // dry run + the conflicting real call
		t.Fatalf("mail calls = %v, want 2", ag.mailRenameCalls)
	}
}

// Wrappers for the steps after the row rename: each records the context error
// it saw; the Domains wrapper cancels the caller's context right after the flip.
type cancelAfterRename struct {
	repository.DomainRepository
	cancel func()
}

func (c *cancelAfterRename) Rename(ctx context.Context, id, name, docRoot string) error {
	err := c.DomainRepository.Rename(ctx, id, name, docRoot)
	c.cancel()
	return err
}

type ctxTeardowns struct {
	*drTeardowns
	ensureCtxErr error
	ensureCalled bool
}

func (c *ctxTeardowns) Ensure(ctx context.Context, name string) error {
	c.ensureCalled, c.ensureCtxErr = true, ctx.Err()
	return c.drTeardowns.Ensure(ctx, name)
}

type ctxZones struct {
	*drDNSZones
	updateCtxErr error
}

func (c *ctxZones) Update(ctx context.Context, z *models.DNSZone) error {
	c.updateCtxErr = ctx.Err()
	return c.drDNSZones.Update(ctx, z)
}

// A request dropped right after the row rename must not skip the old name's
// tombstone or the zone re-key.
func TestRenameDomain_CancelledRequestAfterRowRenameStillTombstonesAndRekeysZone(t *testing.T) {
	rec := &drRecorder{}
	dom := drWebDomain()
	d, _, td := drNewDeps(rec, dom, drHappyOwner())
	ctx, cancel := context.WithCancel(context.Background())
	d.Domains = &cancelAfterRename{DomainRepository: d.Domains, cancel: cancel}
	ctd := &ctxTeardowns{drTeardowns: td}
	d.DomainTeardowns = ctd
	zones := d.DNSZones.(*drDNSZones)
	cz := &ctxZones{drDNSZones: zones}
	d.DNSZones = cz

	if _, err := RenameDomain(ctx, d, &drSched{}, dom, "new.com"); err != nil {
		t.Fatalf("rename must complete: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("test bug: the caller's context was not cancelled")
	}
	if !ctd.ensureCalled || len(td.ensured) != 1 || td.ensured[0] != "old.com" {
		t.Fatalf("old name must be tombstoned, got %v", td.ensured)
	}
	if ctd.ensureCtxErr != nil {
		t.Fatalf("Ensure got a cancelled context: %v", ctd.ensureCtxErr)
	}
	if zones.renamedTo != "new.com" {
		t.Fatalf("zone must be re-keyed to the new name, got %q", zones.renamedTo)
	}
	if cz.updateCtxErr != nil {
		t.Fatalf("DNS zone Update got a cancelled context: %v", cz.updateCtxErr)
	}
}
