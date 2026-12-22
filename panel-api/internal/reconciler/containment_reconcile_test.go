package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type memContainmentRepo struct {
	mu   sync.Mutex
	rows map[string]*models.AccountContainment
}

func newMemCont() *memContainmentRepo {
	return &memContainmentRepo{rows: map[string]*models.AccountContainment{}}
}

func (m *memContainmentRepo) Get(_ context.Context, userID string) (*models.AccountContainment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[userID]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return r, nil
}

func (m *memContainmentRepo) Upsert(_ context.Context, c *models.AccountContainment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[c.UserID] = c
	return nil
}

func (m *memContainmentRepo) Delete(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, userID)
	return nil
}

func (m *memContainmentRepo) ListAll(_ context.Context) ([]models.AccountContainment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []models.AccountContainment
	for _, r := range m.rows {
		out = append(out, *r)
	}
	return out, nil
}

var _ repository.AccountContainmentRepository = (*memContainmentRepo)(nil)

// testDomains mirrors a domain repo returning specific domains for a user.
type testDomains struct {
	repository.DomainRepository
	byUser map[string][]models.Domain
}

func (d *testDomains) ListByUserID(_ context.Context, userID string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	list := d.byUser[userID]
	return list, int64(len(list)), nil
}

// testAliases mirrors WebDomainAliasRepository.
type testAliases struct {
	repository.WebDomainAliasRepository
	byDomainID map[string][]string
}

func (a *testAliases) ListHostnamesByDomainID(_ context.Context, domainID string) ([]string, error) {
	return a.byDomainID[domainID], nil
}

// testServerSettings returns mail-enabled settings for containment tests.
type testServerSettings struct {
	repository.ServerSettingsRepository
	mailEnabled bool
}

func (s *testServerSettings) Get(_ context.Context) (*models.ServerSettings, error) {
	return &models.ServerSettings{MailEnabled: s.mailEnabled}, nil
}

// containTestUserRepo is a minimal UserRepository for containment tests.
type containTestUserRepo struct {
	byID map[string]*models.User
}

func newContainTestUserRepo() *containTestUserRepo {
	return &containTestUserRepo{byID: map[string]*models.User{}}
}

func (m *containTestUserRepo) FindByID(_ context.Context, id string) (*models.User, error) {
	r, ok := m.byID[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return r, nil
}

func (m *containTestUserRepo) put(u *models.User) { m.byID[u.ID] = u }

// Stubs for the rest of the interface — unused in containment tests.
func (m *containTestUserRepo) Create(_ context.Context, _ *models.User) error {
	return errors.New("not implemented")
}
func (m *containTestUserRepo) FindByEmail(_ context.Context, _ string) (*models.User, error) {
	return nil, repository.ErrNotFound
}
func (m *containTestUserRepo) FindByUsername(_ context.Context, _ string) (*models.User, error) {
	return nil, repository.ErrNotFound
}
func (m *containTestUserRepo) FindByIDs(_ context.Context, _ []string) ([]models.User, error) {
	return nil, nil
}
func (m *containTestUserRepo) FindByKratosIdentityID(_ context.Context, _ string) (*models.User, error) {
	return nil, repository.ErrNotFound
}
func (m *containTestUserRepo) List(_ context.Context, _ repository.ListOptions) ([]models.User, int64, error) {
	return nil, 0, nil
}
func (m *containTestUserRepo) Update(_ context.Context, _ *models.User) error { return nil }
func (m *containTestUserRepo) UpdateCLIPHPVersion(_ context.Context, _ string, _ *string) error {
	return nil
}
func (m *containTestUserRepo) UpdateComposerChannel(_ context.Context, _ string, _ *string) error {
	return nil
}
func (m *containTestUserRepo) UpdateUsername(_ context.Context, _ string, _ string) error { return nil }
func (m *containTestUserRepo) UpdateShadowDBUsernames(_ context.Context, _ string, _, _ *string) error {
	return nil
}
func (m *containTestUserRepo) LinkKratosIdentity(_ context.Context, _ string, _ string) error {
	return nil
}
func (m *containTestUserRepo) SetLinuxUID(_ context.Context, _ string, _ uint32) error { return nil }
func (m *containTestUserRepo) SetAdmin(_ context.Context, _ string, _ bool) error      { return nil }
func (m *containTestUserRepo) SetReseller(_ context.Context, _ string, _ bool) error   { return nil }
func (m *containTestUserRepo) SetSuspended(_ context.Context, _ string, _ bool, _ string) error {
	return nil
}
func (m *containTestUserRepo) SetSSHForwardingEnabled(_ context.Context, _ string, _ bool) error {
	return nil
}
func (m *containTestUserRepo) SetDiskUsage(_ context.Context, _ string, _, _ uint64) error {
	return nil
}
func (m *containTestUserRepo) CountAdmins(_ context.Context) (int64, error) { return 0, nil }
func (m *containTestUserRepo) FindAdminsByEmail(_ context.Context) ([]*models.User, error) {
	return nil, nil
}
func (m *containTestUserRepo) SetPackage(_ context.Context, _ string, _ *string) error { return nil }
func (m *containTestUserRepo) UpdateMysqladmin(_ context.Context, _ string, _ *string, _ []byte) error {
	return nil
}
func (m *containTestUserRepo) UpdatePgadmin(_ context.Context, _ string, _ *string, _ []byte) error {
	return nil
}
func (m *containTestUserRepo) ListByReseller(_ context.Context, _ string, _ repository.ListOptions) ([]models.User, int64, error) {
	return nil, 0, nil
}
func (m *containTestUserRepo) Delete(_ context.Context, _ string) error { return nil }

var _ repository.UserRepository = (*containTestUserRepo)(nil)

func uint32p(v uint32) *uint32 { return &v }

func TestReconcileContainment_ResolverTwoUsers(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	un1, un2 := "alice", "bob"
	users.put(&models.User{ID: "u1", Username: &un1, LinuxUID: uint32p(1001)})
	users.put(&models.User{ID: "u2", Username: &un2, LinuxUID: uint32p(1002)})

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}
	cont.rows["u2"] = &models.AccountContainment{UserID: "u2", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	respData := map[string]any{"keys_added": 2, "keys_removed": 0, "total": 2}
	mock.On("contain.resolver.sync", respData)
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	if len(warnings) > 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	calls := mock.Calls()
	found := false
	for _, c := range calls {
		if c.Command == "contain.resolver.sync" {
			found = true
			var p struct {
				Users []map[string]any `json:"users"`
			}
			if err := json.Unmarshal(c.Params, &p); err != nil {
				t.Fatalf("parse params: %v", err)
			}
			if len(p.Users) != 2 {
				t.Fatalf("expected 2 users, got %d", len(p.Users))
			}
			seen := map[string]bool{}
			for _, u := range p.Users {
				seen[u["username"].(string)] = true
			}
			uidSeen := map[uint32]bool{}
			for _, u := range p.Users {
				uidSeen[uint32(u["uid"].(float64))] = true
			}
			if !seen["alice"] || !seen["bob"] {
				t.Fatalf("both users should be in resolver list, got %v", seen)
			}
			if !uidSeen[1001] || !uidSeen[1002] {
				t.Fatalf("both uids should be in resolver list, got %v", uidSeen)
			}
		}
	}
	if !found {
		t.Fatal("expected contain.resolver.sync call")
	}
}

func TestReconcileContainment_ResolverSkipNoUID(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	un1 := "alice"
	users.put(&models.User{ID: "u1", Username: &un1}) // no LinuxUID

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"keys_added": 0, "keys_removed": 0, "total": 0})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	for _, c := range mock.Calls() {
		if c.Command == "contain.resolver.sync" {
			var p struct {
				Users []map[string]any `json:"users"`
			}
			json.Unmarshal(c.Params, &p)
			if len(p.Users) != 0 {
				t.Fatalf("user without uid should be excluded, got %d users", len(p.Users))
			}
		}
	}
}

func TestReconcileContainment_EmptyListSent(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"keys_added": 0, "keys_removed": 0, "total": 0})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	found := false
	for _, c := range mock.Calls() {
		if c.Command == "contain.resolver.sync" {
			found = true
			var p struct {
				Users []map[string]any `json:"users"`
			}
			_ = json.Unmarshal(c.Params, &p)
			if len(p.Users) != 0 {
				t.Fatalf("expected empty users list, got %v", p.Users)
			}
		}
	}
	if !found {
		t.Fatal("expected contain.resolver.sync call even when empty")
	}
}

func TestReconcileContainment_ResolverSyncError(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()

	mock := agent.NewMockClient()
	mock.OnError("contain.resolver.sync", errors.New("refused"))
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	found := false
	for _, w := range warnings {
		if match, _ := regexp.MatchString("resolver_block_not_applied", w); match {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected resolver_block_not_applied warning, got %v", warnings)
	}
}

func TestCollectContainedMailDomains_OwnedPlusAliasLowercasedDedupedSorted(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	domains := &testDomains{
		byUser: map[string][]models.Domain{
			"u1": {
				{ID: "d1", Name: "Example.COM"},
				{ID: "d2", Name: "other.example.com"},
			},
		},
	}
	aliases := &testAliases{
		byDomainID: map[string][]string{
			"d1": {"WWW.Example.COM"},
			"d2": {"OTHER.ALIAS.COM"},
		},
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             domains,
		webDomainAliases:    aliases,
	}
	r.log = discardLogger()

	names := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})

	expected := []string{"example.com", "other.alias.com", "other.example.com", "www.example.com"}
	if len(names) != len(expected) {
		t.Fatalf("expected %d names, got %d: %v", len(expected), len(names), names)
	}
	for i, want := range expected {
		if names[i] != want {
			t.Fatalf("names[%d] = %q, want %q", i, names[i], want)
		}
	}
	// WWW.Example.COM is a duplicate of www.example.com — check dedup
	seen := map[string]int{}
	for _, n := range names {
		seen[n]++
	}
	if seen["example.com"] > 1 {
		t.Fatal("example.com should not be duplicated")
	}
}

func TestReconcileContainment_MailSameListWithin10MinNoCall(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	settings := &testServerSettings{mailEnabled: true}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("mail.contained.sync", map[string]any{"ok": true})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
		serverSettings:      settings,
	}
	r.log = discardLogger()

	// First pass — should call mail.contained.sync
	r.containMu.Lock()
	r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	firstCallCount := 0
	for _, c := range mock.Calls() {
		if c.Command == "mail.contained.sync" {
			firstCallCount++
		}
	}
	if firstCallCount != 1 {
		t.Fatalf("first pass should call mail.contained.sync once, got %d", firstCallCount)
	}

	// Second pass immediately — same hash, should not call
	mock.Reset()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("mail.contained.sync", map[string]any{"ok": true})

	r.containMu.Lock()
	r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	secondCallCount := 0
	for _, c := range mock.Calls() {
		if c.Command == "mail.contained.sync" {
			secondCallCount++
		}
	}
	if secondCallCount != 0 {
		t.Fatalf("second pass within 10 min should NOT call mail.contained.sync, got %d", secondCallCount)
	}
}

func TestReconcileContainment_EmptyDomainsAfterLastRelease(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	settings := &testServerSettings{mailEnabled: true}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("mail.contained.sync", map[string]any{"domains": []string{}})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
		serverSettings:      settings,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	if len(warnings) != 0 {
		t.Fatalf("expected no warnings for empty list, got %v", warnings)
	}

	found := false
	for _, c := range mock.Calls() {
		if c.Command == "mail.contained.sync" {
			found = true
			var p struct {
				Domains []string `json:"domains"`
			}
			json.Unmarshal(c.Params, &p)
			if len(p.Domains) != 0 {
				t.Fatalf("expected empty domains after release, got %v", p.Domains)
			}
		}
	}
	if !found {
		t.Fatal("expected mail.contained.sync call with empty domains list")
	}
}

func TestReconcileContainment_MailSyncErrorWarningAndRetry(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	settings := &testServerSettings{mailEnabled: true}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.OnError("mail.contained.sync", errors.New("refused"))
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
		serverSettings:      settings,
	}
	r.log = discardLogger()

	// First pass — should fail and produce warning
	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	found := false
	for _, w := range warnings {
		if match, _ := regexp.MatchString("mail_hold_not_applied", w); match {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected mail_hold_not_applied warning, got %v", warnings)
	}

	// The hash cache must NOT be updated on error, so next pass retries
	mock.Reset()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	// Do NOT register mail.contained.sync — if called, it'll get "unknown_command" error
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r.containMu.Lock()
	warnings2 := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	callCount := 0
	for _, c := range mock.Calls() {
		if c.Command == "mail.contained.sync" {
			callCount++
		}
	}
	if callCount != 1 {
		t.Fatalf("after failed sync, next pass must retry mail.contained.sync, got %d calls", callCount)
	}
	_ = warnings2
}

func TestContainMuBlocksConcurrentApply(t *testing.T) {
	mock := agent.NewMockClient()
	mock.On("user.egress.apply", map[string]any{"ok": true})

	held := make(chan struct{})
	done := make(chan struct{})

	r := &Reconciler{
		accountContainments: newMemCont(),
		users:               newContainTestUserRepo(),
		agent:               mock,
	}
	r.log = discardLogger()

	go func() {
		r.containMu.Lock()
		close(held)
		time.Sleep(50 * time.Millisecond)
		r.containMu.Unlock()
		close(done)
	}()

	<-held
	r.containMu.Lock()
	r.containMu.Unlock()
	<-done
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}
