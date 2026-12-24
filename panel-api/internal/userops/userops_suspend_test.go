package userops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// fakeSuspendUsers records SetSuspended calls; other UserRepository methods are
// unused (embedded interface panics if called — a guard against scope creep).
type fakeSuspendUsers struct {
	repository.UserRepository
	lastSetID       string
	lastSetVal      bool
	lastSetReason   string
	setSuspendCalls int
	byID            map[string]*models.User
	markers         map[string]bool
	markerErr       error
}

func (f *fakeSuspendUsers) SetSuspended(_ context.Context, id string, v bool, reason string) error {
	f.setSuspendCalls++
	f.lastSetID, f.lastSetVal, f.lastSetReason = id, v, reason
	return nil
}
func (f *fakeSuspendUsers) SetSSHForwardingEnabled(_ context.Context, _ string, _ bool) error {
	return nil
}
func (f *fakeSuspendUsers) FindByUsername(context.Context, string) (*models.User, error) {
	return nil, nil
}
func (f *fakeSuspendUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if u := f.byID[id]; u != nil {
		return u, nil
	}
	return nil, repository.ErrNotFound
}
func (f *fakeSuspendUsers) SetSuspendedWithReseller(_ context.Context, id string, value bool) error {
	if f.markerErr != nil {
		return f.markerErr
	}
	if f.markers == nil {
		f.markers = map[string]bool{}
	}
	f.markers[id] = value
	if u := f.byID[id]; u != nil {
		u.SuspendedWithReseller = value
	}
	return nil
}

type fakeResellerCustomerIDs struct {
	repository.ResellerRepository
	ids []string
}

func (f fakeResellerCustomerIDs) CustomerIDs(context.Context, string) ([]string, error) {
	return f.ids, nil
}

type fakeParentReseller struct {
	fakeResellerCustomerIDs
	users *fakeSuspendUsers
}

func (f fakeParentReseller) SetParent(_ context.Context, id string, parent *string) error {
	if u := f.users.byID[id]; u != nil {
		u.ParentUserID, u.SuspendedWithReseller = parent, false
	}
	if f.users.markers != nil {
		f.users.markers[id] = false
	}
	return nil
}
func (f fakeParentReseller) AttachCustomer(_ context.Context, resellerID, id string) error {
	if u := f.users.byID[id]; u != nil {
		u.ParentUserID = &resellerID
	}
	return nil
}

type fakeSuspendDomains struct {
	repository.DomainRepository
	affected      int64
	lastSuspend   bool
	lastUnsuspend bool
	rows          []models.Domain
}

func (f *fakeSuspendDomains) SuspendByUserID(_ context.Context, userID string) (int64, error) {
	f.lastSuspend = true
	count := int64(0)
	for i := range f.rows {
		if f.rows[i].UserID == userID && f.rows[i].IsEnabled {
			f.rows[i].IsEnabled = false
			f.rows[i].AccountSuspended = true
			count++
		}
	}
	if len(f.rows) > 0 {
		return count, nil
	}
	return f.affected, nil
}

func (f *fakeSuspendDomains) UnsuspendByUserID(_ context.Context, userID string) (int64, error) {
	f.lastUnsuspend = true
	count := int64(0)
	for i := range f.rows {
		if f.rows[i].UserID != userID || !f.rows[i].AccountSuspended {
			continue
		}
		if !f.rows[i].IsQuotaSuspended {
			f.rows[i].IsEnabled = true
			count++
		}
		f.rows[i].AccountSuspended = false
	}
	if len(f.rows) > 0 {
		return count, nil
	}
	return f.affected, nil
}

// Import recordingAgent from purge_test (shared test helper, defined there)
// Note: the test functions reference ag.calls which is populated by Call()

type fakeFtpAccounts struct {
	repository.FtpAccountRepository
}

func (f *fakeFtpAccounts) List(_ context.Context) ([]models.FtpAccount, error) {
	return []models.FtpAccount{}, nil
}

func strptr(s string) *string { return &s }

func TestSuspend_FullCascade(t *testing.T) {
	users := &fakeSuspendUsers{}
	doms := &fakeSuspendDomains{affected: 3}
	ag := &recordingAgent{}
	d := Deps{Users: users, Domains: doms, Agent: ag}
	u := &models.User{ID: "u1", Username: strptr("alice")}

	res, err := Suspend(context.Background(), d, u, "spam")
	if err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if res.AlreadySuspended {
		t.Fatal("res.AlreadySuspended = true, want false")
	}
	if users.setSuspendCalls != 1 || !users.lastSetVal || users.lastSetReason != "spam" {
		t.Errorf("SetSuspended not called with (true,'spam'): calls=%d val=%v reason=%q", users.setSuspendCalls, users.lastSetVal, users.lastSetReason)
	}
	if res.DomainsDisabled != 3 || !doms.lastSuspend {
		t.Errorf("domains: disabled=%d suspendCalled=%v, want 3 + call", res.DomainsDisabled, doms.lastSuspend)
	}
	// OS cascade fired for the linux user.
	// JAB-254: suspension now also locks the tenant's FTP/SFTP aliases.
	// Suspension also flushes Stalwart's login cache, so the user's mailboxes
	// leave webmail at once.
	if len(ag.calls) != 3 || ag.calls[0].method != "user.suspend" || ag.calls[1].method != "ftpaccount.lock_tenant" ||
		ag.calls[2].method != "mail.auth_cache.flush" {
		t.Errorf("agent calls = %+v, want user.suspend, ftpaccount.lock_tenant, mail.auth_cache.flush", ag.calls)
	}
	if res.MailWarning != "" {
		t.Errorf("MailWarning = %q, want none", res.MailWarning)
	}
}

func TestSuspend_AlreadySuspended_NoWrites(t *testing.T) {
	users := &fakeSuspendUsers{}
	res, err := Suspend(context.Background(), Deps{Users: users}, &models.User{ID: "u1", Suspended: true}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if !res.AlreadySuspended {
		t.Error("res.AlreadySuspended = false, want true")
	}
	if users.setSuspendCalls != 0 {
		t.Errorf("SetSuspended called %d times on an already-suspended user, want 0", users.setSuspendCalls)
	}
}

func TestSuspend_NilKratosWarns(t *testing.T) {
	// User has a Kratos identity but no client is wired → a warning, not a fail.
	res, err := Suspend(context.Background(), Deps{Users: &fakeSuspendUsers{}}, &models.User{ID: "u1", KratosIdentityID: strptr("kid")}, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.KratosWarning != "kratos_client_unavailable" {
		t.Errorf("KratosWarning = %q, want kratos_client_unavailable", res.KratosWarning)
	}
}

func TestUnsuspend_ReversesCascade(t *testing.T) {
	users := &fakeSuspendUsers{}
	doms := &fakeSuspendDomains{affected: 2}
	ag := &recordingAgent{}
	d := Deps{Users: users, Domains: doms, Agent: ag}
	u := &models.User{ID: "u1", Username: strptr("alice"), Suspended: true}

	res, err := Unsuspend(context.Background(), d, u)
	if err != nil {
		t.Fatal(err)
	}
	if res.AlreadyActive {
		t.Fatal("res.AlreadyActive = true, want false")
	}
	if users.setSuspendCalls != 1 || users.lastSetVal {
		t.Errorf("SetSuspended not called with false: calls=%d val=%v", users.setSuspendCalls, users.lastSetVal)
	}
	if res.DomainsEnabled != 2 || !doms.lastUnsuspend {
		t.Errorf("domains: enabled=%d unsuspendCalled=%v, want 2 + call", res.DomainsEnabled, doms.lastUnsuspend)
	}
	if len(ag.calls) != 2 || ag.calls[0].method != "user.unsuspend" || ag.calls[1].method != "mail.auth_cache.flush" {
		t.Errorf("agent calls = %+v, want user.unsuspend then mail.auth_cache.flush", ag.calls)
	}
}

func TestSuspendUnsuspendPreservesDomainDisableReasons(t *testing.T) {
	users := &fakeSuspendUsers{}
	doms := &fakeSuspendDomains{rows: []models.Domain{
		{ID: "normal", UserID: "u1", IsEnabled: true},
		{ID: "manual", UserID: "u1", IsEnabled: false},
		{ID: "quota", UserID: "u1", IsEnabled: false, IsQuotaSuspended: true},
	}}
	u := &models.User{ID: "u1"}
	if _, err := Suspend(context.Background(), Deps{Users: users, Domains: doms}, u, "test"); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	u.Suspended = true
	if _, err := Unsuspend(context.Background(), Deps{Users: users, Domains: doms}, u); err != nil {
		t.Fatalf("Unsuspend: %v", err)
	}
	if d := doms.rows[0]; !d.IsEnabled || d.AccountSuspended {
		t.Fatalf("normal domain = enabled:%v account_suspended:%v, want true/false", d.IsEnabled, d.AccountSuspended)
	}
	if d := doms.rows[1]; d.IsEnabled || d.AccountSuspended {
		t.Fatalf("manual domain = enabled:%v account_suspended:%v, want false/false", d.IsEnabled, d.AccountSuspended)
	}
	if d := doms.rows[2]; d.IsEnabled || d.AccountSuspended || !d.IsQuotaSuspended {
		t.Fatalf("quota domain = enabled:%v account_suspended:%v quota:%v, want false/false/true", d.IsEnabled, d.AccountSuspended, d.IsQuotaSuspended)
	}
}

func TestSuspend_CallsSyncFtpHostAccess(t *testing.T) {
	// AC4/AC5: Suspend must call SyncFtpHostAccess (which renders sshd_sync)
	// so the suspension's eligibility clamp takes effect immediately.
	users := &fakeSuspendUsers{}
	ftpAccts := &fakeFtpAccounts{}
	ag := &recordingAgent{}
	d := Deps{Users: users, FtpAccounts: ftpAccts, Agent: ag}
	u := &models.User{ID: "u1", Username: strptr("alice")}

	res, err := Suspend(context.Background(), d, u, "test")
	if err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if res.AlreadySuspended {
		t.Fatal("res.AlreadySuspended = true on first suspend")
	}
	// Should have user.suspend, ftpaccount.lock_tenant, ssh.user.home_chown, and ftpaccount.sshd_sync
	if len(ag.calls) < 4 {
		t.Errorf("agent calls count = %d, want >= 4 (user.suspend, ftpaccount.lock_tenant, ssh.user.home_chown, ftpaccount.sshd_sync)",
			len(ag.calls))
	}
	var hasSshd, hasSync bool
	for _, call := range ag.calls {
		if call.method == "ssh.user.home_chown" {
			hasSshd = true
		}
		if call.method == "ftpaccount.sshd_sync" {
			hasSync = true
		}
	}
	if !hasSshd {
		t.Error("agent calls missing ssh.user.home_chown (needed by SyncFtpHostAccess)")
	}
	if !hasSync {
		t.Error("agent calls missing ftpaccount.sshd_sync (AC4/AC5 guard)")
	}
}

// agentCalled reports whether the recording agent saw method.
func agentCalled(ag *recordingAgent, method string) bool {
	for _, c := range ag.calls {
		if c.method == method {
			return true
		}
	}
	return false
}

// A failed sshd re-render never undoes or blocks the suspension: the
// reconciler converges the FTP access on its next pass.
func TestSuspend_SshdSyncFailureKeepsTheSuspension(t *testing.T) {
	users := &fakeSuspendUsers{}
	ag := &recordingAgent{failOn: map[string]error{"ftpaccount.sshd_sync": errors.New("sshd reload failed")}}
	d := Deps{Users: users, FtpAccounts: &fakeFtpAccounts{}, Agent: ag}
	u := &models.User{ID: "u1", Username: strptr("alice")}

	if _, err := Suspend(context.Background(), d, u, "test"); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if users.setSuspendCalls != 1 || !users.lastSetVal || users.lastSetID != u.ID {
		t.Errorf("SetSuspended: calls=%d val=%v id=%q, want 1 call (true, %q)", users.setSuspendCalls, users.lastSetVal, users.lastSetID, u.ID)
	}
	for _, m := range []string{"user.suspend", "ftpaccount.lock_tenant", "ftpaccount.sshd_sync"} {
		if !agentCalled(ag, m) {
			t.Errorf("agent call %q missing", m)
		}
	}
}

func TestUnsuspend_SshdSyncFailureKeepsTheUnsuspension(t *testing.T) {
	users := &fakeSuspendUsers{}
	ag := &recordingAgent{failOn: map[string]error{"ftpaccount.sshd_sync": errors.New("sshd reload failed")}}
	d := Deps{Users: users, FtpAccounts: &fakeFtpAccounts{}, Agent: ag}
	u := &models.User{ID: "u1", Username: strptr("alice"), Suspended: true}

	if _, err := Unsuspend(context.Background(), d, u); err != nil {
		t.Fatalf("Unsuspend: %v", err)
	}
	if users.setSuspendCalls != 1 || users.lastSetVal || users.lastSetID != u.ID {
		t.Errorf("SetSuspended: calls=%d val=%v id=%q, want 1 call (false, %q)", users.setSuspendCalls, users.lastSetVal, users.lastSetID, u.ID)
	}
	for _, m := range []string{"user.unsuspend", "ftpaccount.sshd_sync"} {
		if !agentCalled(ag, m) {
			t.Errorf("agent call %q missing", m)
		}
	}
}

func TestUnsuspend_CallsSyncFtpHostAccess(t *testing.T) {
	// AC4/AC5: Unsuspend must call SyncFtpHostAccess (which renders sshd_sync)
	// so the unsuspension's eligibility expansion takes effect immediately.
	users := &fakeSuspendUsers{}
	ftpAccts := &fakeFtpAccounts{}
	ag := &recordingAgent{}
	d := Deps{Users: users, FtpAccounts: ftpAccts, Agent: ag}
	u := &models.User{ID: "u1", Username: strptr("alice"), Suspended: true}

	res, err := Unsuspend(context.Background(), d, u)
	if err != nil {
		t.Fatalf("Unsuspend: %v", err)
	}
	if res.AlreadyActive {
		t.Fatal("res.AlreadyActive = true on first unsuspend")
	}
	// Should have user.unsuspend, ssh.user.home_chown, and ftpaccount.sshd_sync
	if len(ag.calls) < 3 {
		t.Errorf("agent calls count = %d, want >= 3 (user.unsuspend, ssh.user.home_chown, ftpaccount.sshd_sync)",
			len(ag.calls))
	}
	var hasSshd, hasSync bool
	for _, call := range ag.calls {
		if call.method == "ssh.user.home_chown" {
			hasSshd = true
		}
		if call.method == "ftpaccount.sshd_sync" {
			hasSync = true
		}
	}
	if !hasSshd {
		t.Error("agent calls missing ssh.user.home_chown (needed by SyncFtpHostAccess)")
	}
	if !hasSync {
		t.Error("agent calls missing ftpaccount.sshd_sync (AC4/AC5 guard)")
	}
}

// The login cache is flushed whether or not the user has a Linux account:
// its mailboxes sign in to webmail through Stalwart, not the OS user. A
// failed flush is reported, because webmail would otherwise stay open.
func TestSuspend_FlushesMailLoginsAndReportsAFailure(t *testing.T) {
	ag := &recordingAgent{retErr: errors.New("agent down")}
	d := Deps{Users: &fakeSuspendUsers{}, Domains: &fakeSuspendDomains{}, Agent: ag}

	res, err := Suspend(context.Background(), d, &models.User{ID: "u1"}, "spam")
	if err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if len(ag.calls) != 1 || ag.calls[0].method != "mail.auth_cache.flush" {
		t.Fatalf("agent calls = %+v, want one mail.auth_cache.flush", ag.calls)
	}
	if !strings.Contains(res.MailWarning, "mail_login_cache_flush_failed") {
		t.Fatalf("MailWarning = %q, want the flush failure", res.MailWarning)
	}

	res2, err := Unsuspend(context.Background(), Deps{Users: &fakeSuspendUsers{}}, &models.User{ID: "u1", Suspended: true})
	if err != nil {
		t.Fatalf("Unsuspend: %v", err)
	}
	if !strings.Contains(res2.MailWarning, "mail_login_cache_flush_skipped") {
		t.Fatalf("MailWarning = %q, want the skipped flush without an agent", res2.MailWarning)
	}
}

func TestResellerSuspendTouchesOnlyPreviouslyActiveCustomers(t *testing.T) {
	active := &models.User{ID: "child-1", Username: strptr("web1")}
	already := &models.User{ID: "child-2", Username: strptr("web2"), Suspended: true}
	users := &fakeSuspendUsers{byID: map[string]*models.User{"child-1": active, "child-2": already}}
	d := Deps{Users: users, Resellers: fakeResellerCustomerIDs{ids: []string{"child-1", "child-2"}}}
	errs := suspendResellerCustomers(context.Background(), d, &models.User{ID: "reseller-id", Username: strptr("zipora")}, "billing")
	if len(errs) != 0 {
		t.Fatalf("customer errors = %v", errs)
	}
	if users.setSuspendCalls != 1 || users.lastSetID != "child-1" || !users.lastSetVal {
		t.Fatalf("suspend calls = %+v", users)
	}
	if !users.markers["child-1"] || users.markers["child-2"] {
		t.Fatalf("suspension markers = %v", users.markers)
	}
}

func TestResellerUnsuspendLiftsOnlyFlaggedCustomers(t *testing.T) {
	flagged := &models.User{ID: "child-1", Username: strptr("web1"), Suspended: true, SuspendedWithReseller: true}
	manual := &models.User{ID: "child-2", Username: strptr("web2"), Suspended: true}
	users := &fakeSuspendUsers{byID: map[string]*models.User{"child-1": flagged, "child-2": manual}, markers: map[string]bool{"child-1": true}}
	d := Deps{Users: users, Resellers: fakeResellerCustomerIDs{ids: []string{"child-1", "child-2"}}}
	errs := unsuspendResellerCustomers(context.Background(), d, &models.User{ID: "reseller-id", Username: strptr("zipora")})
	if len(errs) != 0 {
		t.Fatalf("customer errors = %v", errs)
	}
	if users.setSuspendCalls != 1 || users.lastSetID != "child-1" || users.lastSetVal {
		t.Fatalf("unsuspend calls = %+v", users)
	}
	if users.markers["child-1"] {
		t.Fatalf("reseller marker was not cleared: %v", users.markers)
	}
}

func TestSuspendAlreadySuspendedClearsResellerMarker(t *testing.T) {
	customer := &models.User{ID: "child", Suspended: true, SuspendedWithReseller: true}
	users := &fakeSuspendUsers{byID: map[string]*models.User{"child": customer}, markers: map[string]bool{"child": true}}
	res, err := Suspend(context.Background(), Deps{Users: users}, customer, "abuse")
	if err != nil {
		t.Fatal(err)
	}
	if !res.AlreadySuspended {
		t.Fatal("want AlreadySuspended")
	}
	if customer.SuspendedWithReseller || users.markers[customer.ID] {
		t.Fatal("reseller marker was not cleared")
	}
	d := Deps{Users: users, Resellers: fakeResellerCustomerIDs{ids: []string{"child"}}}
	if errs := unsuspendResellerCustomers(context.Background(), d, &models.User{ID: "r1"}); len(errs) != 0 {
		t.Fatalf("unsuspend errors: %v", errs)
	}
	if !customer.Suspended || users.setSuspendCalls != 0 {
		t.Fatal("customer was lifted by reseller unsuspend")
	}
}

func TestSuspendAlreadySuspendedMarkerClearFailureIsError(t *testing.T) {
	failure := errors.New("marker unavailable")
	users := &fakeSuspendUsers{markerErr: failure}
	_, err := Suspend(context.Background(), Deps{Users: users}, &models.User{ID: "child", Suspended: true, SuspendedWithReseller: true}, "abuse")
	if !errors.Is(err, failure) {
		t.Fatalf("Suspend error = %v, want wrapped marker failure", err)
	}
}

func TestDetachClearsResellerMarker(t *testing.T) {
	parent := "r1"
	customer := &models.User{ID: "child", Suspended: true, SuspendedWithReseller: true, ParentUserID: &parent}
	users := &fakeSuspendUsers{byID: map[string]*models.User{"child": customer}, markers: map[string]bool{"child": true}}
	resellers := &fakeParentReseller{fakeResellerCustomerIDs: fakeResellerCustomerIDs{ids: []string{"child"}}, users: users}
	if err := DetachCustomer(context.Background(), Deps{Users: users, Resellers: resellers}, customer); err != nil {
		t.Fatal(err)
	}
	if err := AttachCustomer(context.Background(), Deps{Resellers: resellers}, &models.User{ID: "r2"}, customer); err != nil {
		t.Fatal(err)
	}
	if _, err := Unsuspend(context.Background(), Deps{Users: users, Resellers: resellers}, &models.User{ID: "r2", IsReseller: true}); err != nil {
		t.Fatal(err)
	}
	if !customer.Suspended || users.setSuspendCalls != 0 {
		t.Fatal("customer was lifted by new reseller unsuspend")
	}
}

func (m *fakeSuspendDomains) ContainDisableByUserID(_ context.Context, _ string) (int64, error) {
	return 0, nil
}

func (m *fakeSuspendDomains) ContainReleaseByUserID(_ context.Context, _ string) (int64, error) {
	return 0, nil
}
