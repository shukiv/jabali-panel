package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type memContainmentRepo struct {
	mu      sync.Mutex
	rows    map[string]*models.AccountContainment
	listErr error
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
	if m.listErr != nil {
		return nil, m.listErr
	}
	var out []models.AccountContainment
	for _, r := range m.rows {
		out = append(out, *r)
	}
	return out, nil
}

func (m *memContainmentRepo) MergeEffects(_ context.Context, row *models.AccountContainment) (*models.AccountContainment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.rows[row.UserID]
	if ok {
		row.Egress = existing.Egress || row.Egress
		row.Cron = existing.Cron || row.Cron
		row.Mail = existing.Mail || row.Mail
		row.SiteOffline = existing.SiteOffline || row.SiteOffline
		row.Docker = existing.Docker || row.Docker
		row.ContainedAt = existing.ContainedAt
	}
	copy := *row
	m.rows[row.UserID] = &copy
	return &copy, nil
}

func (m *memContainmentRepo) ClearEffects(_ context.Context, userID string, effects *repository.ClearableEffects) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if effects == nil {
		_, ok := m.rows[userID]
		delete(m.rows, userID)
		return ok, nil
	}
	r, ok := m.rows[userID]
	if !ok {
		return false, nil
	}
	if effects.Egress {
		r.Egress = false
	}
	if effects.Cron {
		r.Cron = false
	}
	if effects.Mail {
		r.Mail = false
	}
	if effects.SiteOffline {
		r.SiteOffline = false
	}
	if effects.Docker {
		r.Docker = false
	}
	if !r.Egress && !r.Cron && !r.Mail && !r.SiteOffline && !r.Docker {
		delete(m.rows, userID)
		return true, nil
	}
	return false, nil
}

var _ repository.AccountContainmentRepository = (*memContainmentRepo)(nil)

type testDomains struct {
	repository.DomainRepository
	byUser  map[string][]models.Domain
	listErr error
}

func (d *testDomains) ListByUserID(_ context.Context, userID string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	if d.listErr != nil {
		return nil, 0, d.listErr
	}
	list := d.byUser[userID]
	return list, int64(len(list)), nil
}

type testAliases struct {
	repository.WebDomainAliasRepository
	byDomainID map[string][]string
	listErr    error
}

func (a *testAliases) ListHostnamesByDomainID(_ context.Context, domainID string) ([]string, error) {
	if a.listErr != nil {
		return nil, a.listErr
	}
	return a.byDomainID[domainID], nil
}

type testServerSettings struct {
	repository.ServerSettingsRepository
	mailEnabled bool
	getErr      error
}

func (s *testServerSettings) Get(_ context.Context) (*models.ServerSettings, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return &models.ServerSettings{MailEnabled: s.mailEnabled}, nil
}

type containTestUserRepo struct {
	byID       map[string]*models.User
	findByIDFn func(ctx context.Context, id string) (*models.User, error)
	// liveNames: usernames FindByUsername finds; usernameErr is returned
	// instead when set.
	liveNames   map[string]bool
	usernameErr error
	// liveUIDs overrides the uid of a live name (a nil value = no uid yet);
	// a live name not listed gets uid 9999.
	liveUIDs map[string]*uint32
}

func newContainTestUserRepo() *containTestUserRepo {
	return &containTestUserRepo{byID: map[string]*models.User{}}
}

func (m *containTestUserRepo) FindByID(ctx context.Context, id string) (*models.User, error) {
	if m.findByIDFn != nil {
		return m.findByIDFn(ctx, id)
	}
	r, ok := m.byID[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return r, nil
}

func (m *containTestUserRepo) put(u *models.User) { m.byID[u.ID] = u }

func (m *containTestUserRepo) Create(_ context.Context, _ *models.User) error {
	return errors.New("not implemented")
}
func (m *containTestUserRepo) FindByEmail(_ context.Context, _ string) (*models.User, error) {
	return nil, repository.ErrNotFound
}
func (m *containTestUserRepo) FindByUsername(_ context.Context, name string) (*models.User, error) {
	if m.usernameErr != nil {
		return nil, m.usernameErr
	}
	if m.liveNames[name] {
		uid := uint32(9999)
		uidp := &uid
		if v, ok := m.liveUIDs[name]; ok {
			uidp = v
		}
		return &models.User{ID: "live-" + name, Username: &name, LinuxUID: uidp}, nil
	}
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
func (m *containTestUserRepo) SetLinuxUID(_ context.Context, _ string, _ *uint32) error {
	return nil
}
func (m *containTestUserRepo) SetAdmin(_ context.Context, _ string, _ bool) error    { return nil }
func (m *containTestUserRepo) SetReseller(_ context.Context, _ string, _ bool) error { return nil }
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
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	foundWarning := false
	for _, w := range warnings {
		if match, _ := regexp.MatchString("resolver_block_not_applied.*has no uid", w); match {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("expected resolver_block_not_applied warning for user without uid, got %v", warnings)
	}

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

func TestReconcileContainment_ResolverFindByIDError(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	users.findByIDFn = func(ctx context.Context, id string) (*models.User, error) {
		return nil, errors.New("db down")
	}

	mock := agent.NewMockClient()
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
		if match, _ := regexp.MatchString("resolver_block_not_applied.*db down", w); match {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected resolver_block_not_applied warning for FindByID error, got %v", warnings)
	}

	for _, c := range mock.Calls() {
		if c.Command == "contain.resolver.sync" {
			t.Fatal("contain.resolver.sync must not be called when FindByID fails")
		}
	}
}

func TestReconcileContainment_ListAllError(t *testing.T) {
	cont := newMemCont()
	cont.listErr = errors.New("db down")
	users := newContainTestUserRepo()

	mock := agent.NewMockClient()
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
		if match, _ := regexp.MatchString("containment_not_applied.*db down", w); match {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected containment_not_applied warning, got %v", warnings)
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

	names, leftOut, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(leftOut) > 0 {
		t.Fatalf("expected no leftOut names, got %v", leftOut)
	}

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
	seenCount := map[string]int{}
	for _, n := range names {
		seenCount[n]++
	}
	if seenCount["example.com"] > 1 {
		t.Fatal("example.com should not be duplicated")
	}
}

func TestCollectContainedMailDomains_IDNA(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	domains := &testDomains{
		byUser: map[string][]models.Domain{
			"u1": {
				{ID: "d1", Name: "xn--bcher-kva.example"},
				{ID: "d2", Name: "Bücher.Example"},
			},
		},
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             domains,
	}
	r.log = discardLogger()

	names, leftOut, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(leftOut) > 0 {
		t.Fatalf("expected no leftOut names, got %v", leftOut)
	}

	sort.Strings(names)

	// xn--bcher-kva.example stays as is (ASCII)
	// Bücher.Example → xn--bcher-kva.example (IDN A-label)
	expected := []string{"xn--bcher-kva.example"}
	for _, n := range names {
		if n != "xn--bcher-kva.example" {
			t.Fatalf("expected xn--bcher-kva.example, got %q", n)
		}
	}
	if len(names) != len(expected) {
		t.Fatalf("expected %d name, got %d: %v", len(expected), len(names), names)
	}
}

func TestCollectContainedMailDomains_RefusedNameSkipped(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	domains := &testDomains{
		byUser: map[string][]models.Domain{
			"u1": {
				{ID: "d1", Name: "valid.example.com"},
				{ID: "d2", Name: "-invalid.com"}, // starts with hyphen
			},
		},
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             domains,
	}
	r.log = discardLogger()

	names, leftOut, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(names) != 1 || names[0] != "valid.example.com" {
		t.Fatalf("expected only valid name, got %v", names)
	}
	if len(leftOut) != 1 {
		t.Fatalf("expected 1 leftOut name, got %v", leftOut)
	}
	if match, _ := regexp.MatchString("refused by name check", leftOut[0]); !match {
		t.Fatalf("expected leftOut to mention refused by name check, got %q", leftOut[0])
	}
}

func TestCollectContainedMailDomains_ListByUserIDError(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	domains := &testDomains{
		listErr: errors.New("db down"),
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             domains,
	}
	r.log = discardLogger()

	_, _, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err == nil {
		t.Fatal("expected error from ListByUserID failure")
	}
}

func TestCollectContainedMailDomains_AliasesError(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	domains := &testDomains{
		byUser: map[string][]models.Domain{
			"u1": {{ID: "d1", Name: "example.com"}},
		},
	}
	aliases := &testAliases{
		listErr: errors.New("db down"),
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             domains,
		webDomainAliases:    aliases,
	}
	r.log = discardLogger()

	_, _, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err == nil {
		t.Fatal("expected error from ListHostnamesByDomainID failure")
	}
}

func TestCollectContainedMailDomains_TooManyDomains(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	domains := make([]models.Domain, 5001)
	for i := 0; i < 5001; i++ {
		domains[i] = models.Domain{ID: "d" + fmt.Sprintf("%d", i), Name: fmt.Sprintf("dom%d.example.com", i)}
	}

	td := &testDomains{
		byUser: map[string][]models.Domain{"u1": domains},
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             td,
	}
	r.log = discardLogger()

	names, _, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err == nil {
		t.Fatalf("expected error for too many domains, got %d names", len(names))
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

func TestReconcileContainment_MailListErrorNoSyncCall(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	settings := &testServerSettings{mailEnabled: true}

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("user.egress.apply", map[string]any{"ok": true})
	mock.On("mail.contained.sync", map[string]any{"ok": true})

	domains := &testDomains{
		listErr: errors.New("db down"),
	}

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
		serverSettings:      settings,
		domains:             domains,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	found := false
	for _, w := range warnings {
		if match, _ := regexp.MatchString("mail_hold_not_applied.*db down", w); match {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected mail_hold_not_applied warning, got %v", warnings)
	}

	// mail.contained.sync must NOT be called at all
	for _, c := range mock.Calls() {
		if c.Command == "mail.contained.sync" {
			t.Fatal("mail.contained.sync must not be called when domain listing fails")
		}
	}
}

func TestReconcileContainment_MailSettingsErrorWhenHasMail(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	settings := &testServerSettings{getErr: errors.New("settings unavailable")}

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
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

	found := false
	for _, w := range warnings {
		if match, _ := regexp.MatchString("mail_hold_not_applied.*settings unavailable", w); match {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected mail_hold_not_applied warning for settings error when hasMail, got %v", warnings)
	}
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

func TestReconcileContainment_RefusedNameWarning(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	settings := &testServerSettings{mailEnabled: true}

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	domains := &testDomains{
		byUser: map[string][]models.Domain{
			"u1": {
				{ID: "d1", Name: "valid.example.com"},
				{ID: "d2", Name: "-invalid.com"},
			},
		},
	}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("mail.contained.sync", map[string]any{"ok": true})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
		serverSettings:      settings,
		domains:             domains,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	found := false
	for _, w := range warnings {
		if match, _ := regexp.MatchString("mail_hold_not_applied: .* refused by name check", w); match && !strings.Contains(w, "IDN:") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected mail_hold_not_applied warning for refused name, got %v", warnings)
	}

	// valid.example.com must be sent in the mail payload
	for _, c := range mock.Calls() {
		if c.Command == "mail.contained.sync" {
			var p struct {
				Domains []string `json:"domains"`
			}
			json.Unmarshal(c.Params, &p)
			hasValid := false
			for _, d := range p.Domains {
				if d == "valid.example.com" {
					hasValid = true
				}
			}
			if !hasValid {
				t.Fatalf("expected valid.example.com in mail payload, got %v", p.Domains)
			}
		}
	}
}

func TestReconcileContainment_IDNAErrorWarning(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	settings := &testServerSettings{mailEnabled: true}

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	// a name containing a non-breaking space (\u00a0) is disallowed by IDNA2008
	// and causes idna.Lookup.ToASCII to return an error.
	domains := &testDomains{
		byUser: map[string][]models.Domain{
			"u1": {
				{ID: "d1", Name: "valid.example.com"},
				{ID: "d2", Name: "bad.\u00a0.example.com"},
			},
		},
	}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("mail.contained.sync", map[string]any{"ok": true})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
		serverSettings:      settings,
		domains:             domains,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	found := false
	for _, w := range warnings {
		if match, _ := regexp.MatchString("mail_hold_not_applied: .* refused by name check \\(IDN:", w); match {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected mail_hold_not_applied warning for IDNA error, got %v", warnings)
	}

	// valid.example.com must still be sent
	for _, c := range mock.Calls() {
		if c.Command == "mail.contained.sync" {
			var p struct {
				Domains []string `json:"domains"`
			}
			json.Unmarshal(c.Params, &p)
			hasValid := false
			for _, d := range p.Domains {
				if d == "valid.example.com" {
					hasValid = true
				}
			}
			if !hasValid {
				t.Fatalf("expected valid.example.com in mail payload despite IDNA error, got %v", p.Domains)
			}
		}
	}
}

func TestCollectContainedMailDomains_AliasOfRefusedDomain(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	// domain name is refused by pattern, but its alias is valid and must be sent
	domains := &testDomains{
		byUser: map[string][]models.Domain{
			"u1": {
				{ID: "d1", Name: "-refused.com"},
			},
		},
	}
	aliases := &testAliases{
		byDomainID: map[string][]string{
			"d1": {"alias.example.com"},
		},
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             domains,
		webDomainAliases:    aliases,
	}
	r.log = discardLogger()

	names, leftOut, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(leftOut) != 1 {
		t.Fatalf("expected 1 leftOut (refused domain name), got %v", leftOut)
	}
	if match, _ := regexp.MatchString("refused by name check", leftOut[0]); !match {
		t.Fatalf("expected refused by name check in leftOut, got %q", leftOut[0])
	}
	if len(names) != 1 || names[0] != "alias.example.com" {
		t.Fatalf("expected alias of refused domain to be sent, got %v", names)
	}
}

func TestReconcileContainment_ResolverSyncWithWarningDoesNotStoreSum(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	un1 := "alice"
	users.put(&models.User{ID: "u1", Username: &un1, LinuxUID: uint32p(1001)})

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"users": 1, "warnings": []string{"dbus reload failed: test"}})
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
		if strings.Contains(w, "resolver_block_not_applied: dbus reload failed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected resolver_block_not_applied warning, got %v", warnings)
	}

	if r.containResolverSum != "" {
		t.Fatal("containResolverSum must not be stored when there are warnings")
	}

	mock.Reset()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r.containMu.Lock()
	r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	callCount := 0
	for _, c := range mock.Calls() {
		if c.Command == "contain.resolver.sync" {
			callCount++
		}
	}
	if callCount != 1 {
		t.Fatalf("after warning, next pass must call contain.resolver.sync again, got %d calls", callCount)
	}
}

func TestReconcileContainment_ResolverCleanResponseStoresSum(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	un1 := "alice"
	users.put(&models.User{ID: "u1", Username: &un1, LinuxUID: uint32p(1001)})

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", map[string]any{"users": 1})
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

	for _, w := range warnings {
		if strings.Contains(w, "resolver_block_not_applied") {
			t.Fatalf("unexpected warning: %s", w)
		}
	}

	if r.containResolverSum == "" {
		t.Fatal("containResolverSum must be stored on clean response")
	}

	mock.Reset()
	mock.On("contain.resolver.sync", map[string]any{"ok": true})
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r.containMu.Lock()
	r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	for _, c := range mock.Calls() {
		if c.Command == "contain.resolver.sync" {
			t.Fatal("contain.resolver.sync must not be called again within 10 min for same sum")
		}
	}
}

func TestReconcileContainment_ResolverUnreadableResponseWarning(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	un1 := "alice"
	users.put(&models.User{ID: "u1", Username: &un1, LinuxUID: uint32p(1001)})

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("contain.resolver.sync", json.RawMessage(`"invalid"`))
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
		if strings.Contains(w, "resolver_block_not_applied: unreadable agent response") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected unreadable agent response warning, got %v", warnings)
	}
}

func TestReconcileContainment_UsersNotWiredNoResolverCall(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("user.egress.apply", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               nil,
		agent:               mock,
	}
	r.log = discardLogger()

	r.containMu.Lock()
	warnings := r.reconcileContainment(context.Background())
	r.containMu.Unlock()

	found := false
	for _, w := range warnings {
		if strings.Contains(w, "resolver_block_not_applied: users repository not wired") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected users repository not wired warning, got %v", warnings)
	}

	for _, c := range mock.Calls() {
		if c.Command == "contain.resolver.sync" {
			t.Fatal("contain.resolver.sync must not be called when users repo is not wired")
		}
	}
}

func TestCollectContainedMailDomains_ExceedsListByUserIDLimit(t *testing.T) {
	cont := newMemCont()
	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Mail: true, Egress: true, Reason: "x", Source: "auto", ContainedAt: now, UpdatedAt: now}

	fakeDomains := &testDomainsWithTotal{
		byUser: map[string]testDomainsTotalEntry{
			"u1": {
				domains: make([]models.Domain, 10000),
				total:   10001,
			},
		},
	}
	for i := 0; i < 10000; i++ {
		fakeDomains.byUser["u1"].domains[i] = models.Domain{ID: fmt.Sprintf("d%d", i), Name: fmt.Sprintf("dom%d.example.com", i)}
	}

	r := &Reconciler{
		accountContainments: cont,
		domains:             fakeDomains,
	}
	r.log = discardLogger()

	_, _, err := r.collectContainedMailDomains(context.Background(), []models.AccountContainment{*cont.rows["u1"]})
	if err == nil {
		t.Fatal("expected error when total > len(domains)")
	}
	if !strings.Contains(err.Error(), "exceed 10000") {
		t.Fatalf("expected 'exceed 10000' in error, got %q", err.Error())
	}
}

type testDomainsTotalEntry struct {
	domains []models.Domain
	total   int64
}

type testDomainsWithTotal struct {
	repository.DomainRepository
	byUser map[string]testDomainsTotalEntry
}

func (d *testDomainsWithTotal) ListByUserID(_ context.Context, userID string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	entry := d.byUser[userID]
	return entry.domains, entry.total, nil
}

func TestApplyContainment_EgressNotAppliedForMissingPolicy(t *testing.T) {
	cont := newMemCont()
	users := newContainTestUserRepo()
	un1 := "alice"
	users.put(&models.User{ID: "u1", Username: &un1, LinuxUID: uint32p(1001)})

	now := time.Now()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Egress: true, Reason: "x", Source: "manual", ContainedAt: now, UpdatedAt: now}

	mock := agent.NewMockClient()
	mock.On("user.egress.apply", map[string]any{"ok": true})
	mock.On("contain.resolver.sync", map[string]any{"ok": true})

	r := &Reconciler{
		accountContainments: cont,
		users:               users,
		agent:               mock,
		userEgressPolicies:  &fakeEgressPolicyRepoForApply{},
	}
	r.log = discardLogger()

	warnings := r.ApplyContainment(context.Background())

	found := false
	for _, w := range warnings {
		if strings.Contains(w, "egress_not_applied:") && strings.Contains(w, "has no egress policy") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected egress_not_applied warning for contained user with missing policy, got %v", warnings)
	}
}

func TestApplyUserEgress_UnreadableResponseWarning(t *testing.T) {
	mock := agent.NewMockClient()
	mock.On("user.egress.apply", json.RawMessage(`"invalid"`))

	r := &Reconciler{
		userEgressPolicies: &fakeEgressPolicyRepoForApply{},
		agent:              mock,
	}
	r.log = discardLogger()

	warnings, _ := r.reconcileUserEgress(context.Background())

	found := false
	for _, w := range warnings {
		if w == "egress_result_unreadable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected egress_result_unreadable warning, got %v", warnings)
	}
}

type fakeEgressPolicyRepoForApply struct {
	repository.UserEgressPolicyRepository
}

func (f *fakeEgressPolicyRepoForApply) SeedMissing(context.Context, string, time.Time) (int64, error) {
	return 0, nil
}

func (f *fakeEgressPolicyRepoForApply) ListAllForReconcile(context.Context) ([]repository.PolicyForReconcile, error) {
	return nil, nil
}

func (f *fakeEgressPolicyRepoForApply) ListLoopbackAppPorts(context.Context) ([]repository.LoopbackAppPort, error) {
	return nil, nil
}

func (m *containTestUserRepo) FindAllByEmail(context.Context, string, int) ([]models.User, error) {
	return nil, nil
}
func (m *containTestUserRepo) SetPasswordHash(context.Context, string, string) error {
	return nil
}
func (m *containTestUserRepo) SetPackageID(context.Context, string, *string) error {
	return nil
}
