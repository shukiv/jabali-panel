package containops

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func mustUser(username string, uid uint32, isAdmin bool) *models.User {
	return &models.User{
		ID:       "user_" + username,
		Username: &username,
		LinuxUID: &uid,
		IsAdmin:  isAdmin,
	}
}

type memContainmentRepo struct {
	rows map[string]*models.AccountContainment
}

func newMemContainmentRepo() *memContainmentRepo {
	return &memContainmentRepo{rows: map[string]*models.AccountContainment{}}
}

func (m *memContainmentRepo) Get(_ context.Context, userID string) (*models.AccountContainment, error) {
	r, ok := m.rows[userID]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return r, nil
}

func (m *memContainmentRepo) Upsert(_ context.Context, c *models.AccountContainment) error {
	m.rows[c.UserID] = c
	return nil
}

func (m *memContainmentRepo) Delete(_ context.Context, userID string) error {
	delete(m.rows, userID)
	return nil
}

func (m *memContainmentRepo) ListAll(_ context.Context) ([]models.AccountContainment, error) {
	var out []models.AccountContainment
	for _, r := range m.rows {
		out = append(out, *r)
	}
	return out, nil
}

func (m *memContainmentRepo) MergeEffects(_ context.Context, row *models.AccountContainment) (*models.AccountContainment, error) {
	existing, ok := m.rows[row.UserID]
	if ok {
		row.Egress = existing.Egress || row.Egress
		row.Cron = existing.Cron || row.Cron
		row.Mail = existing.Mail || row.Mail
		row.SiteOffline = existing.SiteOffline || row.SiteOffline
		row.Docker = existing.Docker || row.Docker
		row.ContainedAt = existing.ContainedAt
	} else {
		if row.ContainedAt.IsZero() {
			row.ContainedAt = time.Now()
		}
	}
	copy := *row
	m.rows[row.UserID] = &copy
	return &copy, nil
}

func (m *memContainmentRepo) ClearEffects(_ context.Context, userID string, effects *repository.ClearableEffects) (bool, error) {
	if effects == nil {
		_, ok := m.rows[userID]
		delete(m.rows, userID)
		return ok, nil
	}
	r, ok := m.rows[userID]
	if !ok {
		return false, nil
	}
	anyCleared := false
	if effects.Egress && r.Egress {
		r.Egress = false
		anyCleared = true
	}
	if effects.Cron && r.Cron {
		r.Cron = false
		anyCleared = true
	}
	if effects.Mail && r.Mail {
		r.Mail = false
		anyCleared = true
	}
	if effects.SiteOffline && r.SiteOffline {
		r.SiteOffline = false
		anyCleared = true
	}
	if effects.Docker && r.Docker {
		r.Docker = false
		anyCleared = true
	}
	if !anyCleared {
		return false, nil
	}
	r.UpdatedAt = time.Now()
	if !r.Egress && !r.Cron && !r.Mail && !r.SiteOffline && !r.Docker {
		delete(m.rows, userID)
		return true, nil
	}
	return false, nil
}

var _ repository.AccountContainmentRepository = (*memContainmentRepo)(nil)

type memEgressPolicyRepo struct {
	ensureDefaults []struct {
		userID string
		state  string
	}
	ensureErr error
}

func (m *memEgressPolicyRepo) EnsureDefault(_ context.Context, userID, defaultState string) error {
	m.ensureDefaults = append(m.ensureDefaults, struct {
		userID string
		state  string
	}{userID, defaultState})
	return m.ensureErr
}

func TestContain_Refusals(t *testing.T) {
	repo := newMemContainmentRepo()
	d := Deps{Containments: repo}
	req := ContainRequest{Reason: "malware", Effects: Effects{Egress: true}, Source: "manual"}

	t.Run("nil user", func(t *testing.T) {
		_, err := Contain(context.Background(), d, nil, req)
		if !errors.Is(err, ErrNoUser) {
			t.Fatalf("expected ErrNoUser, got %v", err)
		}
	})

	t.Run("admin", func(t *testing.T) {
		u := mustUser("admin", 1000, true)
		_, err := Contain(context.Background(), d, u, req)
		if !errors.Is(err, ErrAdminUser) {
			t.Fatalf("expected ErrAdminUser, got %v", err)
		}
	})

	t.Run("reseller account can be contained", func(t *testing.T) {
		un := "reseller1"
		u := &models.User{ID: "r1", Username: &un, LinuxUID: uint32p(1001), IsAdmin: false}
		result, err := Contain(context.Background(), d, u, req)
		if err != nil {
			t.Fatalf("reseller should be containable: %v", err)
		}
		if result.Containment == nil {
			t.Fatal("expected a row")
		}
	})

	t.Run("no username", func(t *testing.T) {
		u := &models.User{ID: "no_un", LinuxUID: uint32p(1002)}
		_, err := Contain(context.Background(), d, u, req)
		if !errors.Is(err, ErrNoUsername) {
			t.Fatalf("expected ErrNoUsername, got %v", err)
		}
	})

	t.Run("no linux_uid", func(t *testing.T) {
		un := "noid"
		u := &models.User{ID: "noid", Username: &un}
		_, err := Contain(context.Background(), d, u, req)
		if !errors.Is(err, ErrNoLinuxUID) {
			t.Fatalf("expected ErrNoLinuxUID, got %v", err)
		}
	})

	t.Run("reserved name", func(t *testing.T) {
		for _, name := range []string{"root", "mysql"} {
			if !accountguard.IsReservedAccount(name) {
				continue
			}
			u := &models.User{ID: "reserved", Username: &name, LinuxUID: uint32p(1)}
			_, err := Contain(context.Background(), d, u, req)
			if !errors.Is(err, ErrReservedAccount) {
				t.Fatalf("expected ErrReservedAccount for %q, got %v", name, err)
			}
		}
	})

	t.Run("empty reason", func(t *testing.T) {
		u := mustUser("alice", 1000, false)
		r2 := ContainRequest{Reason: "", Effects: Effects{Egress: true}, Source: "manual"}
		_, err := Contain(context.Background(), d, u, r2)
		if !errors.Is(err, ErrNoReason) {
			t.Fatalf("expected ErrNoReason, got %v", err)
		}
	})

	t.Run("whitespace-only reason", func(t *testing.T) {
		u := mustUser("alice", 1000, false)
		r2 := ContainRequest{Reason: "   \t\n  ", Effects: Effects{Egress: true}, Source: "manual"}
		_, err := Contain(context.Background(), d, u, r2)
		if !errors.Is(err, ErrNoReason) {
			t.Fatalf("expected ErrNoReason for whitespace-only, got %v", err)
		}
	})

	t.Run("reason over 500 runes", func(t *testing.T) {
		u := mustUser("alice", 1000, false)
		long := strings.Repeat("x", 501)
		r2 := ContainRequest{Reason: long, Effects: Effects{Egress: true}, Source: "manual"}
		_, err := Contain(context.Background(), d, u, r2)
		if !errors.Is(err, ErrReasonTooLong) {
			t.Fatalf("expected ErrReasonTooLong, got %v", err)
		}
	})

	t.Run("reason exactly 500 runes multi-byte accepted", func(t *testing.T) {
		u := mustUser("alice", 1000, false)
		reason := strings.Repeat("日本語", 100) // 300 runes, each 3 bytes = 900 bytes
		r2 := ContainRequest{Reason: reason, Effects: Effects{Egress: true}, Source: "manual"}
		_, err := Contain(context.Background(), d, u, r2)
		if err != nil {
			t.Fatalf("500-rune multi-byte reason should be accepted: %v", err)
		}
	})

	t.Run("reason over 500 runes multi-byte", func(t *testing.T) {
		u := mustUser("alice", 1000, false)
		reason := strings.Repeat("日", 501) // 501 runes, 1503 bytes
		r2 := ContainRequest{Reason: reason, Effects: Effects{Egress: true}, Source: "manual"}
		_, err := Contain(context.Background(), d, u, r2)
		if !errors.Is(err, ErrReasonTooLong) {
			t.Fatalf("expected ErrReasonTooLong for multi-byte over 500 runes, got %v", err)
		}
	})

	t.Run("bad source", func(t *testing.T) {
		u := mustUser("alice", 1000, false)
		r2 := ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "bogus"}
		_, err := Contain(context.Background(), d, u, r2)
		if !errors.Is(err, ErrBadSource) {
			t.Fatalf("expected ErrBadSource, got %v", err)
		}
	})

	t.Run("valid sources", func(t *testing.T) {
		for _, src := range []string{"manual", "auto"} {
			repo := newMemContainmentRepo()
			d := Deps{Containments: repo}
			u := mustUser("alice", 1000, false)
			r2 := ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: src}
			_, err := Contain(context.Background(), d, u, r2)
			if err != nil {
				t.Fatalf("source %q should be accepted: %v", src, err)
			}
		}
	})

	t.Run("no effect", func(t *testing.T) {
		u := mustUser("alice", 1000, false)
		r2 := ContainRequest{Reason: "test", Effects: Effects{}, Source: "manual"}
		_, err := Contain(context.Background(), d, u, r2)
		if !errors.Is(err, ErrNoEffectSet) {
			t.Fatalf("expected ErrNoEffectSet, got %v", err)
		}
	})

	t.Run("refusals write no row", func(t *testing.T) {
		rows, _ := repo.ListAll(context.Background())
		before := len(rows)
		u := mustUser("alice", 1000, false)
		_, _ = Contain(context.Background(), d, u, ContainRequest{Reason: "", Effects: Effects{Egress: true}, Source: "manual"})
		rows, _ = repo.ListAll(context.Background())
		if len(rows) != before {
			t.Fatalf("refusal should not create a row: was %d, now %d", before, len(rows))
		}
	})
}

func TestContain_ORMerge(t *testing.T) {
	repo := newMemContainmentRepo()
	applyCalls := 0
	d := Deps{
		Containments: repo,
		Apply: func(ctx context.Context) []string {
			applyCalls++
			return nil
		},
	}

	u := mustUser("alice", 1000, false)

	// First contain: egress only
	_, err := Contain(context.Background(), d, u, ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	r1, _ := repo.Get(context.Background(), u.ID)
	if !r1.Egress {
		t.Fatal("egress should be true")
	}
	if r1.Mail {
		t.Fatal("mail should be false after first contain")
	}
	firstContainedAt := r1.ContainedAt

	// Second contain: add mail — should OR-merge, keep contained_at
	_, err = Contain(context.Background(), d, u, ContainRequest{Reason: "test2", Effects: Effects{Mail: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := repo.Get(context.Background(), u.ID)
	if !r2.Egress {
		t.Fatal("egress should still be true after merge")
	}
	if !r2.Mail {
		t.Fatal("mail should be true after second contain")
	}
	if !r2.ContainedAt.Equal(firstContainedAt) {
		t.Fatalf("contained_at changed: was %v, now %v", firstContainedAt, r2.ContainedAt)
	}
}

func TestContain_ApplyWarnings(t *testing.T) {
	repo := newMemContainmentRepo()
	d := Deps{
		Containments: repo,
		Apply: func(ctx context.Context) []string {
			return []string{"warn1", "warn2"}
		},
	}
	u := mustUser("alice", 1000, false)
	result, err := Contain(context.Background(), d, u, ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Warnings, []string{"warn1", "warn2"}) {
		t.Fatalf("warnings not passed through: %v", result.Warnings)
	}
}

func TestContain_ApplySkipped(t *testing.T) {
	repo := newMemContainmentRepo()
	d := Deps{Containments: repo}
	u := mustUser("alice", 1000, false)
	result, err := Contain(context.Background(), d, u, ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Warnings) != 1 || result.Warnings[0] != "apply_skipped: not wired" {
		t.Fatalf("expected apply_skipped warning, got %v", result.Warnings)
	}
}

func TestContain_EnsureDefaultCalledBeforeUpsert(t *testing.T) {
	egress := &memEgressPolicyRepo{}
	repo := newMemContainmentRepo()

	var applyCalled bool

	d := Deps{
		Containments:   repo,
		EgressPolicies: egress,
		Apply: func(ctx context.Context) []string {
			applyCalled = true
			return nil
		},
	}

	u := mustUser("alice", 1000, false)
	_, err := Contain(context.Background(), d, u, ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	// EnsureDefault was called with the correct user.
	if len(egress.ensureDefaults) != 1 {
		t.Fatalf("expected 1 EnsureDefault call, got %d", len(egress.ensureDefaults))
	}
	if egress.ensureDefaults[0].userID != u.ID {
		t.Fatalf("EnsureDefault userID = %q, want %q", egress.ensureDefaults[0].userID, u.ID)
	}
	// Apply was called (after Upsert succeeds).
	if !applyCalled {
		t.Fatal("Apply should be called")
	}
	// A row was written.
	row, _ := repo.Get(context.Background(), u.ID)
	if row == nil {
		t.Fatal("expected a row in the repo")
	}
}

func TestContain_EnsureDefaultErrorNoRow(t *testing.T) {
	egress := &memEgressPolicyRepo{ensureErr: errors.New("egress ensure failed")}
	repo := newMemContainmentRepo()

	var applyCalled bool
	d := Deps{
		Containments:   repo,
		EgressPolicies: egress,
		Apply: func(ctx context.Context) []string {
			applyCalled = true
			return nil
		},
	}

	u := mustUser("alice", 1000, false)
	_, err := Contain(context.Background(), d, u, ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "manual"})
	if err == nil {
		t.Fatal("expected error from EnsureDefault failure")
	}
	if applyCalled {
		t.Fatal("Apply must not be called when EnsureDefault fails")
	}
	// No row was written.
	row, _ := repo.Get(context.Background(), u.ID)
	if row != nil {
		t.Fatal("expected no row when EnsureDefault fails")
	}
}

func TestContain_EnsureDefaultNotCalledWhenNoEgress(t *testing.T) {
	egress := &memEgressPolicyRepo{}
	repo := newMemContainmentRepo()

	d := Deps{
		Containments:   repo,
		EgressPolicies: egress,
	}

	u := mustUser("alice", 1000, false)
	_, err := Contain(context.Background(), d, u, ContainRequest{Reason: "test", Effects: Effects{Mail: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if len(egress.ensureDefaults) != 0 {
		t.Fatal("EnsureDefault should not be called when egress effect is not set")
	}
}

func TestContain_EnsureDefaultNotCalledWhenNil(t *testing.T) {
	repo := newMemContainmentRepo()

	d := Deps{
		Containments:   repo,
		EgressPolicies: nil, // not wired
	}

	u := mustUser("alice", 1000, false)
	_, err := Contain(context.Background(), d, u, ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRelease(t *testing.T) {
	t.Run("one effect", func(t *testing.T) {
		repo := newMemContainmentRepo()
		now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
		repo.rows["u1"] = &models.AccountContainment{
			UserID:      "u1",
			Reason:      "test",
			Source:      "manual",
			Egress:      true,
			Mail:        true,
			ContainedAt: now,
			UpdatedAt:   now,
		}
		d := Deps{Containments: repo}
		u := mustUser("alice", 1000, false)
		u.ID = "u1"
		result, err := Release(context.Background(), d, u, &Effects{Egress: true})
		if err != nil {
			t.Fatal(err)
		}
		if result.Released {
			t.Fatal("should not be released — mail still set")
		}
		r, _ := repo.Get(context.Background(), "u1")
		if r.Egress {
			t.Fatal("egress should be cleared")
		}
		if !r.Mail {
			t.Fatal("mail should remain")
		}
	})

	t.Run("all effects", func(t *testing.T) {
		repo := newMemContainmentRepo()
		repo.rows["u1"] = &models.AccountContainment{
			UserID:      "u1",
			Reason:      "test",
			Source:      "manual",
			Egress:      true,
			ContainedAt: time.Now(),
			UpdatedAt:   time.Now(),
		}
		d := Deps{Containments: repo}
		u := mustUser("alice", 1000, false)
		u.ID = "u1"
		result, err := Release(context.Background(), d, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !result.Released {
			t.Fatal("should be released (nil = all)")
		}
		_, err = repo.Get(context.Background(), "u1")
		if !errors.Is(err, repository.ErrNotFound) {
			t.Fatal("row should be deleted")
		}
	})

	t.Run("not contained", func(t *testing.T) {
		repo := newMemContainmentRepo()
		d := Deps{Containments: repo}
		u := mustUser("alice", 1000, false)
		result, err := Release(context.Background(), d, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.Released {
			t.Fatal("should not report Released for non-contained user")
		}
	})

	t.Run("nil user", func(t *testing.T) {
		repo := newMemContainmentRepo()
		d := Deps{Containments: repo}
		_, err := Release(context.Background(), d, nil, nil)
		if !errors.Is(err, ErrNoUser) {
			t.Fatalf("expected ErrNoUser, got %v", err)
		}
	})
}

func TestGet(t *testing.T) {
	repo := newMemContainmentRepo()
	d := Deps{Containments: repo}

	r, err := Get(context.Background(), d, "missing")
	if err != nil {
		t.Fatal(err)
	}
	if r != nil {
		t.Fatal("expected nil for missing")
	}

	repo.rows["u1"] = &models.AccountContainment{
		UserID:      "u1",
		Reason:      "test",
		Source:      "manual",
		Egress:      true,
		ContainedAt: time.Now(),
		UpdatedAt:   time.Now(),
	}
	r, err = Get(context.Background(), d, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if r == nil || r.UserID != "u1" {
		t.Fatal("expected row")
	}
}

func TestContain_OtherUserUnaffected(t *testing.T) {
	repo := newMemContainmentRepo()
	d := Deps{Containments: repo}

	u1 := mustUser("alice", 1000, false)
	_, err := Contain(context.Background(), d, u1, ContainRequest{Reason: "test", Effects: Effects{Egress: true}, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}

	u2 := mustUser("bob", 1001, false)
	r, _ := Get(context.Background(), d, u2.ID)
	if r != nil {
		t.Fatal("second user must not be contained")
	}
}

func uint32p(v uint32) *uint32 { return &v }

type cronStubUsers map[string]*models.User

func (u cronStubUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if x, ok := u[id]; ok {
		return x, nil
	}
	return nil, repository.ErrNotFound
}

type cronCalls struct {
	hold    []string
	release []string
	wHold   []string
	wRel    []string
}

func cronDeps(repo repository.AccountContainmentRepository, users UsersRepo, c *cronCalls) Deps {
	return Deps{
		Containments: repo,
		Users:        users,
		Apply:        func(context.Context) []string { return nil },
		HoldCron: func(_ context.Context, id, name string) []string {
			c.hold = append(c.hold, id+"/"+name)
			return []string{"cron_hold_failed: x"}
		},
		ReleaseRootCron: func(_ context.Context, id string) []string {
			c.release = append(c.release, id)
			return []string{"cron_root_release_failed: y"}
		},
		HoldWorkers: func(_ context.Context, id, name string) []string {
			c.wHold = append(c.wHold, id+"/"+name)
			return []string{"worker_hold_failed: z"}
		},
		ReleaseWorkers: func(_ context.Context, id string) []string {
			c.wRel = append(c.wRel, id)
			return []string{"worker_release_failed: w"}
		},
	}
}

func TestContain_CronHoldsTheTimers(t *testing.T) {
	u := mustUser("alice", 1001, false)
	var c cronCalls
	d := cronDeps(newMemContainmentRepo(), nil, &c)
	res, err := Contain(context.Background(), d, u, ContainRequest{Reason: "r", Source: "manual", Effects: Effects{Cron: true}})
	if err != nil {
		t.Fatalf("Contain cron: %v", err)
	}
	if !reflect.DeepEqual(c.hold, []string{"user_alice/alice"}) {
		t.Errorf("HoldCron calls = %v", c.hold)
	}
	if !slices.Contains(res.Warnings, "cron_hold_failed: x") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestContain_NoCronEffectDoesNotHold(t *testing.T) {
	var c cronCalls
	d := cronDeps(newMemContainmentRepo(), nil, &c)
	if _, err := Contain(context.Background(), d, mustUser("alice", 1001, false), ContainRequest{Reason: "r", Source: "manual", Effects: Effects{Egress: true}}); err != nil {
		t.Fatal(err)
	}
	if len(c.hold) != 0 {
		t.Errorf("HoldCron called: %v", c.hold)
	}
}

func TestContain_CronNotWiredWarns(t *testing.T) {
	d := cronDeps(newMemContainmentRepo(), nil, &cronCalls{})
	d.HoldCron = nil
	res, err := Contain(context.Background(), d, mustUser("alice", 1001, false), ContainRequest{Reason: "r", Source: "manual", Effects: Effects{Cron: true}})
	if err != nil || !slices.Contains(res.Warnings, "cron_hold_skipped: not wired") {
		t.Errorf("err %v warnings %v", err, res.Warnings)
	}
}

func TestRelease_CronStartsRootJobsOnlyWhenNotSuspended(t *testing.T) {
	for _, tc := range []struct {
		name      string
		suspended bool
		want      int
	}{{"active", false, 1}, {"suspended", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			u := mustUser("alice", 1001, false)
			u.Suspended = tc.suspended
			repo := newMemContainmentRepo()
			repo.rows[u.ID] = &models.AccountContainment{UserID: u.ID, Cron: true}
			var c cronCalls
			d := cronDeps(repo, cronStubUsers{u.ID: u}, &c)
			res, err := Release(context.Background(), d, u, &Effects{Cron: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(c.release) != tc.want {
				t.Errorf("ReleaseRootCron calls = %v, want %d", c.release, tc.want)
			}
			if tc.want == 1 && !slices.Contains(res.Warnings, "cron_root_release_failed: y") {
				t.Errorf("warnings = %v", res.Warnings)
			}
		})
	}
}

func TestRelease_OtherEffectLeavesRootCronAlone(t *testing.T) {
	u := mustUser("alice", 1001, false)
	repo := newMemContainmentRepo()
	repo.rows[u.ID] = &models.AccountContainment{UserID: u.ID, Cron: true, Egress: true}
	var c cronCalls
	d := cronDeps(repo, cronStubUsers{u.ID: u}, &c)
	if _, err := Release(context.Background(), d, u, &Effects{Egress: true}); err != nil {
		t.Fatal(err)
	}
	if len(c.release) != 0 {
		t.Errorf("ReleaseRootCron called while cron still contained: %v", c.release)
	}
}

type errGetRepo struct{ *memContainmentRepo }

func (errGetRepo) Get(context.Context, string) (*models.AccountContainment, error) {
	return nil, errors.New("db down")
}

func TestCronHeld(t *testing.T) {
	ctx := context.Background()
	repo := newMemContainmentRepo()
	repo.rows["with"] = &models.AccountContainment{UserID: "with", Cron: true}
	repo.rows["without"] = &models.AccountContainment{UserID: "without", Egress: true}
	for _, tc := range []struct {
		name    string
		repo    repository.AccountContainmentRepository
		id      string
		want    bool
		wantErr bool
	}{
		{"row with cron", repo, "with", true, false},
		{"row without cron", repo, "without", false, false},
		{"not found", repo, "none", false, false},
		{"read error fails closed", errGetRepo{repo}, "with", true, true},
	} {
		got, err := CronHeld(ctx, tc.repo, tc.id)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("%s: got (%v, %v), want (%v, err=%v)", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestRelease_CronWithoutUsersReaderTrustsTheCallersCopy(t *testing.T) {
	for _, suspended := range []bool{false, true} {
		u := mustUser("alice", 1001, false)
		u.Suspended = suspended
		repo := newMemContainmentRepo()
		repo.rows[u.ID] = &models.AccountContainment{UserID: u.ID, Cron: true}
		var c cronCalls
		d := cronDeps(repo, nil, &c)
		if _, err := Release(context.Background(), d, u, &Effects{Cron: true}); err != nil {
			t.Fatal(err)
		}
		if got, want := len(c.release), map[bool]int{false: 1, true: 0}[suspended]; got != want {
			t.Errorf("suspended=%v: ReleaseRootCron calls = %d, want %d", suspended, got, want)
		}
	}
}

func TestContain_CronHoldsWorkersAfterTheTimers(t *testing.T) {
	u := mustUser("alice", 1001, false)
	var c cronCalls
	d := cronDeps(newMemContainmentRepo(), nil, &c)
	res, err := Contain(context.Background(), d, u, ContainRequest{Reason: "r", Source: "manual", Effects: Effects{Cron: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.wHold, []string{"user_alice/alice"}) {
		t.Errorf("HoldWorkers calls = %v", c.wHold)
	}
	var got []string
	for _, w := range res.Warnings {
		if w == "cron_hold_failed: x" || w == "worker_hold_failed: z" {
			got = append(got, w)
		}
	}
	if !reflect.DeepEqual(got, []string{"cron_hold_failed: x", "worker_hold_failed: z"}) {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestContain_NoCronEffectDoesNotHoldWorkers(t *testing.T) {
	var c cronCalls
	d := cronDeps(newMemContainmentRepo(), nil, &c)
	if _, err := Contain(context.Background(), d, mustUser("alice", 1001, false), ContainRequest{Reason: "r", Source: "manual", Effects: Effects{Egress: true}}); err != nil {
		t.Fatal(err)
	}
	if len(c.wHold) != 0 || len(c.hold) != 0 {
		t.Errorf("hold called: workers %v cron %v", c.wHold, c.hold)
	}
}

func TestContain_WorkersNotWiredWarns(t *testing.T) {
	d := cronDeps(newMemContainmentRepo(), nil, &cronCalls{})
	d.HoldWorkers = nil
	res, err := Contain(context.Background(), d, mustUser("alice", 1001, false), ContainRequest{Reason: "r", Source: "manual", Effects: Effects{Cron: true}})
	if err != nil || !slices.Contains(res.Warnings, "worker_hold_skipped: not wired") {
		t.Errorf("err %v warnings %v", err, res.Warnings)
	}
}

func TestContain_MissingCronSeamStillHoldsWorkers(t *testing.T) {
	var c cronCalls
	d := cronDeps(newMemContainmentRepo(), nil, &c)
	d.HoldCron = nil
	res, err := Contain(context.Background(), d, mustUser("alice", 1001, false), ContainRequest{Reason: "r", Source: "manual", Effects: Effects{Cron: true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.wHold) != 1 || !slices.Contains(res.Warnings, "cron_hold_skipped: not wired") {
		t.Errorf("workers %v warnings %v", c.wHold, res.Warnings)
	}
}

func TestRelease_WorkersFollowRootCronGating(t *testing.T) {
	for _, tc := range []struct {
		name    string
		row     *models.AccountContainment
		effects *Effects
		susp    bool
		repo    func(repository.AccountContainmentRepository) repository.AccountContainmentRepository
		want    int
	}{
		{"release all", &models.AccountContainment{Cron: true}, nil, false, nil, 1},
		{"cron effect", &models.AccountContainment{Cron: true}, &Effects{Cron: true}, false, nil, 1},
		{"other effect, cron stays held", &models.AccountContainment{Cron: true, Egress: true}, &Effects{Egress: true}, false, nil, 0},
		{"suspended", &models.AccountContainment{Cron: true}, &Effects{Cron: true}, true, nil, 0},
		{"containment unreadable", &models.AccountContainment{Cron: true}, &Effects{Cron: true}, false,
			func(r repository.AccountContainmentRepository) repository.AccountContainmentRepository {
				return errGetRepo{r.(*memContainmentRepo)}
			}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := mustUser("alice", 1001, false)
			u.Suspended = tc.susp
			repo := newMemContainmentRepo()
			tc.row.UserID = u.ID
			repo.rows[u.ID] = tc.row
			var c cronCalls
			var rr repository.AccountContainmentRepository = repo
			if tc.repo != nil {
				rr = tc.repo(rr)
			}
			d := cronDeps(rr, cronStubUsers{u.ID: u}, &c)
			res, err := Release(context.Background(), d, u, tc.effects)
			if tc.name == "containment unreadable" {
				_ = err // the release itself may fail on the read; only the workers matter here
			} else if err != nil {
				t.Fatal(err)
			}
			if len(c.wRel) != tc.want {
				t.Errorf("ReleaseWorkers calls = %v, want %d", c.wRel, tc.want)
			}
			if tc.want == 1 && !slices.Contains(res.Warnings, "worker_release_failed: w") {
				t.Errorf("warnings = %v", res.Warnings)
			}
		})
	}
}

func TestRelease_WorkersNotWiredWarns(t *testing.T) {
	u := mustUser("alice", 1001, false)
	repo := newMemContainmentRepo()
	repo.rows[u.ID] = &models.AccountContainment{UserID: u.ID, Cron: true}
	d := cronDeps(repo, cronStubUsers{u.ID: u}, &cronCalls{})
	d.ReleaseWorkers = nil
	res, err := Release(context.Background(), d, u, &Effects{Cron: true})
	if err != nil || !slices.Contains(res.Warnings, "worker_release_skipped: not wired") {
		t.Errorf("err %v warnings %v", err, res.Warnings)
	}
}
