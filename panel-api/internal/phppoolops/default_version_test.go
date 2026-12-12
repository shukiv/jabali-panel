package phppoolops_test

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// dvPools is an in-memory pool store with the real query semantics that
// matter here: one default per user (earliest created_at, then id).
type dvPools struct {
	mu       sync.Mutex
	pools    map[string]*models.PHPPool
	merged   []string
	mergeErr error
	listErr  error
	// carried and replaced are what MergeVersionedIntoDefault reports.
	carried, replaced []string
}

func newDVPools(ps ...*models.PHPPool) *dvPools {
	f := &dvPools{pools: map[string]*models.PHPPool{}}
	for _, p := range ps {
		f.pools[p.ID] = p
	}
	return f
}

func (f *dvPools) ListDefaultPools(ctx context.Context) ([]models.PHPPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var all []models.PHPPool
	for _, p := range f.pools {
		all = append(all, *p)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].ID < all[j].ID
		}
		return all[i].CreatedAt.Before(all[j].CreatedAt)
	})
	seen := map[string]bool{}
	var out []models.PHPPool
	for _, p := range all {
		if !seen[p.UserID] {
			seen[p.UserID] = true
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *dvPools) FindByUserAndVersion(ctx context.Context, userID, phpVersion string) (*models.PHPPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.pools {
		if p.UserID == userID && p.PHPVersion == phpVersion {
			cp := *p
			return &cp, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (f *dvPools) Update(ctx context.Context, p *models.PHPPool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *p
	f.pools[p.ID] = &cp
	return nil
}

func (f *dvPools) MergeVersionedIntoDefault(ctx context.Context, def *models.PHPPool, versionedID, version string) ([]string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.merged = append(f.merged, def.ID+":"+versionedID+":"+version)
	if f.mergeErr != nil {
		return nil, nil, f.mergeErr
	}
	delete(f.pools, versionedID)
	def.PHPVersion = version
	def.Status = "pending"
	def.LastError = nil
	cp := *def
	f.pools[def.ID] = &cp
	return f.carried, f.replaced, nil
}

func (f *dvPools) get(id string) models.PHPPool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.pools[id]
}

type dvUsers map[string]*models.User

func (u dvUsers) FindByID(ctx context.Context, id string) (*models.User, error) {
	if x, ok := u[id]; ok {
		return x, nil
	}
	return nil, repository.ErrNotFound
}

func dvUser(id, name string) *models.User {
	n := name
	return &models.User{ID: id, Username: &n}
}

func dvPool(id, userID, version string, createdAt int64, status string) *models.PHPPool {
	return &models.PHPPool{
		ID: id, UserID: userID, PHPVersion: version, Status: status,
		CreatedAt: time.Unix(createdAt, 0),
	}
}

func TestMoveDefaultPools_OnlyDefaultPoolsOnOldVersionMove(t *testing.T) {
	t.Parallel()
	pools := newDVPools(
		dvPool("p1", "u1", "8.4", 1, "active"),
		dvPool("p1v", "u1", "8.5", 2, "active"), // u1's own 8.5 pool: not a default
		dvPool("p2", "u2", "8.5", 1, "active"),  // default already on another version
		dvPool("p3", "u3", "8.4", 1, "active"),
		dvPool("p3b", "u3", "8.3", 2, "active"), // per-domain pool on another version
		dvPool("p4d", "u4", "8.5", 1, "active"), // default on another version...
		dvPool("p4v", "u4", "8.4", 2, "active"), // ...and a per-domain pool on the old one
	)
	users := dvUsers{"u1": dvUser("u1", "one"), "u2": dvUser("u2", "two"), "u3": dvUser("u3", "three"), "u4": dvUser("u4", "four")}

	moved, skipped, err := phppoolops.MoveDefaultPools(context.Background(), pools, users, "8.4", "8.6")
	require.NoError(t, err)
	assert.Empty(t, skipped)
	require.Len(t, moved, 2)
	assert.ElementsMatch(t, []string{"u1", "u3"}, []string{moved[0].UserID, moved[1].UserID})

	assert.Equal(t, "8.6", pools.get("p1").PHPVersion)
	assert.Equal(t, "pending", pools.get("p1").Status, "a moved pool must be pending so the reconciler re-applies it")
	assert.Equal(t, "8.6", pools.get("p3").PHPVersion)
	assert.Equal(t, "pending", pools.get("p3").Status)

	for _, id := range []string{"p1v", "p2", "p3b", "p4d", "p4v"} {
		p := pools.get(id)
		assert.Equal(t, "active", p.Status, "pool %s must be untouched", id)
	}
	assert.Equal(t, "8.5", pools.get("p1v").PHPVersion)
	assert.Equal(t, "8.3", pools.get("p3b").PHPVersion)
	assert.Equal(t, "8.4", pools.get("p4v").PHPVersion)
}

func TestMoveDefaultPools_MergesCollisionAndSkipsSuspendedAndNoLinuxAccount(t *testing.T) {
	t.Parallel()
	pools := newDVPools(
		dvPool("p5", "u5", "8.4", 1, "active"),
		dvPool("p5x", "u5", "8.6", 2, "active"), // separate 8.6 pool: collision
		dvPool("p6", "u6", "8.4", 1, "active"),  // suspended
		dvPool("p7", "u7", "8.4", 1, "active"),  // admin, no Linux account
		dvPool("p8", "u8", "8.4", 1, "active"),  // no username
		dvPool("p9", "u9", "8.4", 1, "active"),  // owner row missing
	)
	suspended := dvUser("u6", "six")
	suspended.Suspended = true
	admin := dvUser("u7", "seven")
	admin.IsAdmin = true
	noName := &models.User{ID: "u8"}
	users := dvUsers{"u5": dvUser("u5", "five"), "u6": suspended, "u7": admin, "u8": noName}
	pools.carried = []string{"memory_limit", "opcache.memory_consumption"}
	pools.replaced = []string{"opcache.memory_consumption"}

	moved, skipped, err := phppoolops.MoveDefaultPools(context.Background(), pools, users, "8.4", "8.6")
	require.NoError(t, err)
	require.Len(t, moved, 1)
	assert.Equal(t, "p5x", moved[0].MergedPoolID)
	// The merge's INI override report reaches the moved account (CLI + API).
	assert.Equal(t, []string{"memory_limit", "opcache.memory_consumption"}, moved[0].CarriedIniOverrides)
	assert.Equal(t, []string{"opcache.memory_consumption"}, moved[0].ReplacedIniOverrides)
	assert.Equal(t, []string{"p5:p5x:8.6"}, pools.merged)
	assert.NotContains(t, pools.pools, "p5x")
	require.Len(t, skipped, 4)
	byUser := map[string]phppoolops.SkippedAccount{}
	for _, s := range skipped {
		byUser[s.UserID] = s
	}
	assert.Equal(t, "suspended", byUser["u6"].Reason)
	assert.Equal(t, "no_linux_account", byUser["u7"].Reason)
	assert.Equal(t, "no_linux_account", byUser["u8"].Reason)
	assert.Equal(t, "user_not_found", byUser["u9"].Reason)

	for _, id := range []string{"p6", "p7", "p8", "p9"} {
		p := pools.get(id)
		assert.Equal(t, "8.4", p.PHPVersion, "skipped pool %s must keep its version", id)
		assert.Equal(t, "active", p.Status, "skipped pool %s must not be marked pending", id)
	}
	assert.Equal(t, "8.6", pools.get("p5").PHPVersion)
	assert.Equal(t, "pending", pools.get("p5").Status)
}

func TestMoveDefaultPools_MergeErrorStopsMove(t *testing.T) {
	pools := newDVPools(dvPool("p1", "u1", "8.4", 1, "active"), dvPool("p1v", "u1", "8.6", 2, "active"), dvPool("p2", "u2", "8.4", 3, "active"))
	pools.mergeErr = errors.New("merge failed")
	moved, skipped, err := phppoolops.MoveDefaultPools(context.Background(), pools, dvUsers{"u1": dvUser("u1", "one"), "u2": dvUser("u2", "two")}, "8.4", "8.6")
	require.ErrorContains(t, err, "merge failed")
	assert.Empty(t, moved)
	assert.Empty(t, skipped)
	assert.Equal(t, "8.4", pools.get("p1").PHPVersion)
}

func TestMoveDefaultPools_SameVersionDoesNothing(t *testing.T) {
	t.Parallel()
	pools := newDVPools(dvPool("p1", "u1", "8.6", 1, "active"))
	moved, skipped, err := phppoolops.MoveDefaultPools(context.Background(), pools, dvUsers{"u1": dvUser("u1", "one")}, "8.6", "8.6")
	require.NoError(t, err)
	assert.Empty(t, moved)
	assert.Empty(t, skipped)
	assert.Equal(t, "active", pools.get("p1").Status)
}

func TestSwitchDefaultPoolVersion_MarksPendingAndReportsCollision(t *testing.T) {
	t.Parallel()
	pools := newDVPools(dvPool("p1", "u1", "8.4", 1, "active"), dvPool("p1x", "u1", "8.6", 2, "active"))
	cur, err := pools.FindByUserAndVersion(context.Background(), "u1", "8.4")
	require.NoError(t, err)

	err = phppoolops.SwitchDefaultPoolVersion(context.Background(), pools, cur, "8.5")
	require.NoError(t, err)
	got := pools.get("p1")
	assert.Equal(t, "8.5", got.PHPVersion)
	assert.Equal(t, "pending", got.Status)

	cur, err = pools.FindByUserAndVersion(context.Background(), "u1", "8.5")
	require.NoError(t, err)
	err = phppoolops.SwitchDefaultPoolVersion(context.Background(), pools, cur, "8.6")
	var ve *phppoolops.VersionPoolExistsError
	require.True(t, errors.As(err, &ve), "want VersionPoolExistsError, got %v", err)
	assert.Equal(t, "p1x", ve.PoolID)
	assert.Equal(t, "8.5", pools.get("p1").PHPVersion, "a collision must not change the pool")
}

func TestCountDefaultPoolsByVersion(t *testing.T) {
	t.Parallel()
	pools := newDVPools(
		dvPool("a", "u1", "8.4", 1, "active"), dvPool("a2", "u1", "8.6", 2, "active"),
		dvPool("b", "u2", "8.6", 1, "active"), dvPool("c", "u3", "8.4", 1, "active"),
	)
	counts, err := phppoolops.CountDefaultPoolsByVersion(context.Background(), pools)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"8.4": 2, "8.6": 1}, counts)
}

func TestMoveSource(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "8.3", phppoolops.MoveSource(&models.ServerSettings{DefaultPHPVersion: "8.3"}))
	assert.Equal(t, phppoolops.FallbackDefaultPHPVersion, phppoolops.MoveSource(&models.ServerSettings{}))
}

// A move to the version that already is the default has no old default to
// take accounts from; the hint names the versions the accounts are on and the
// two steps that move them (GH #2698).
func TestAlreadyDefaultHint(t *testing.T) {
	t.Parallel()
	const first = "8.6 was already the default, so no account was on an old default."
	cases := []struct {
		name    string
		pools   []*models.PHPPool
		listErr error
		from    string
		want    string
	}{
		{
			name:  "version was not the default",
			pools: []*models.PHPPool{dvPool("a", "u1", "8.4", 1, "active")},
			from:  "8.4",
			want:  "",
		},
		{
			name: "one other version",
			pools: []*models.PHPPool{
				dvPool("a", "u1", "8.4", 1, "active"), dvPool("b", "u2", "8.4", 1, "active"),
				dvPool("c", "u3", "8.6", 1, "active"),
			},
			from: "8.6",
			want: first + " To move the accounts on 8.4: run `jabali php version default 8.4`, then `jabali php version default 8.6 --move-existing`.",
		},
		{
			name: "several other versions",
			pools: []*models.PHPPool{
				dvPool("a", "u1", "8.4", 1, "active"), dvPool("b", "u2", "8.3", 1, "active"),
				dvPool("c", "u3", "8.6", 1, "active"), dvPool("d", "u4", "8.4", 1, "active"),
			},
			from: "8.6",
			want: first + " To move the accounts on 8.3 or 8.4: run `jabali php version default <old>` with one of them, then `jabali php version default 8.6 --move-existing`; repeat for each.",
		},
		{
			name:  "every account already on the version",
			pools: []*models.PHPPool{dvPool("a", "u1", "8.6", 1, "active")},
			from:  "8.6",
			want:  first,
		},
		{
			name:    "pool list fails",
			listErr: errors.New("db down"),
			from:    "8.6",
			want:    first + " To move the accounts on <old>: run `jabali php version default <old>`, then `jabali php version default 8.6 --move-existing`.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pools := newDVPools(tc.pools...)
			pools.listErr = tc.listErr
			assert.Equal(t, tc.want, phppoolops.AlreadyDefaultHint(context.Background(), pools, tc.from, "8.6"))
		})
	}
}

func TestReadyForDefault(t *testing.T) {
	t.Parallel()
	vs := []phppoolops.VersionState{
		{Version: "8.4", Installed: true, FPMRunning: true},
		{Version: "8.5", Installed: true, FPMRunning: false},
		{Version: "8.6", Installed: false, FPMRunning: true},
	}
	assert.True(t, phppoolops.ReadyForDefault(vs, "8.4"))
	assert.False(t, phppoolops.ReadyForDefault(vs, "8.5"))
	assert.False(t, phppoolops.ReadyForDefault(vs, "8.6"))
	assert.False(t, phppoolops.ReadyForDefault(vs, "7.4"))
}

func TestIsSupportedPHPVersion(t *testing.T) {
	t.Parallel()
	assert.True(t, phppoolops.IsSupportedPHPVersion("8.6"))
	assert.False(t, phppoolops.IsSupportedPHPVersion("8.7"))
	assert.False(t, phppoolops.IsSupportedPHPVersion("8.4 "))
	assert.False(t, phppoolops.IsSupportedPHPVersion(""))
}
