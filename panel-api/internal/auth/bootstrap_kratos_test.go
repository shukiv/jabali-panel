package auth_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// fakeKratos implements auth.KratosIdentityWriter for bootstrap tests.
// Captures calls so assertions can inspect the exact request payload the
// bootstrap path produces (email, is_admin, hash prefix).
type fakeKratos struct {
	createdID        string
	existedID        string
	createErr        error
	deleteCalled     bool
	deleteErr        error
	lastTraits       kratosclient.AdminTraits
	lastPasswordHash string
	lastDeleteID     string
	replaceErr       error
	replaceCalls     int
	replacedHolder   string
	replacedHash     string
	replacedTraits   kratosclient.AdminTraits
	replacementID    string
}

func (f *fakeKratos) CreateIdentityWithPassword(_ context.Context, traits kratosclient.AdminTraits, hash string) (string, error) {
	f.lastTraits = traits
	f.lastPasswordHash = hash
	if f.existedID != "" {
		return f.existedID, kratosclient.ErrIdentityExisted
	}
	if f.createErr != nil {
		return "", f.createErr
	}
	return f.createdID, nil
}

func (f *fakeKratos) ReplaceOrphanIdentity(_ context.Context, holder string, traits kratosclient.AdminTraits, hash string) (string, error) {
	f.replaceCalls++
	f.replacedHolder, f.replacedHash, f.replacedTraits = holder, hash, traits
	if f.replaceErr != nil {
		return "", f.replaceErr
	}
	return f.replacementID, nil
}

func (f *fakeKratos) DeleteIdentity(_ context.Context, id string) error {
	f.deleteCalled = true
	f.lastDeleteID = id
	return f.deleteErr
}

func TestBootstrapAdmin_Kratos_CreatesIdentityAndLinks(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	k := &fakeKratos{createdID: "kratos-uuid-abc"}

	res, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@example.com", Password: "strongpass", BcryptCost: testCost,
		Kratos: k,
	})
	require.NoError(t, err)
	assert.True(t, res.Created)
	assert.Equal(t, "kratos-uuid-abc", res.KratosIdentityID,
		"BootstrapResult must surface the Kratos identity so install.sh logs can reference it")

	// Traits passed to Kratos must reflect the admin role (is_admin=true,
	// exactly email/username from the panel row).
	assert.Equal(t, "admin@example.com", k.lastTraits.Email)
	assert.True(t, k.lastTraits.IsAdmin, "bootstrap admin always has is_admin=true")

	// Panel row must be updated with the kratos_identity_id so the
	// middleware can resolve Kratos UUIDs → panel ULID on first login.
	u, err := users.FindByEmail(context.Background(), "admin@example.com")
	require.NoError(t, err)
	require.NotNil(t, u.KratosIdentityID, "panel row must be linked after bootstrap")
	assert.Equal(t, "kratos-uuid-abc", *u.KratosIdentityID)
	assert.True(t, auth.VerifyPassword(u.PasswordHash, "strongpass"),
		"bcrypt passthrough — same hash lives in both systems")
}

func TestBootstrapAdmin_Kratos_RollsBackPanelOnKratosFailure(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	k := &fakeKratos{createErr: errors.New("kratos 500: schema violation")}

	res, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@example.com", Password: "strongpass", BcryptCost: testCost,
		Kratos: k,
	})
	require.Error(t, err, "kratos failure must propagate")
	assert.False(t, res.Created, "no row should remain for a failed atomic insert")
	assert.Contains(t, err.Error(), "create kratos identity")

	// Panel row must be rolled back — the whole point of the compensating
	// transaction. Subsequent retries must succeed, so a ghost row
	// from the first attempt can't linger.
	_, findErr := users.FindByEmail(context.Background(), "admin@example.com")
	assert.ErrorIs(t, findErr, repository.ErrNotFound,
		"panel row must be deleted when kratos create fails")
}

func TestBootstrapAdmin_Kratos_IdempotentOnExistingAdmin(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	// Seed an existing linked admin — simulates a re-run after first-boot
	// already completed. Bootstrap must see it and NOT call Kratos.
	u := seedUser(t, users, "admin@example.com", "originalpw", true)
	kid := "kratos-uuid-existing"
	u.KratosIdentityID = &kid
	require.NoError(t, users.Update(context.Background(), u))

	k := &fakeKratos{createdID: "should-not-be-used"}
	res, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@example.com", Password: "newpw-from-env", BcryptCost: testCost,
		Kratos: k,
	})
	require.NoError(t, err)
	assert.False(t, res.Created)
	assert.NotEmpty(t, res.ExistingID)
	assert.Equal(t, kid, res.KratosIdentityID,
		"existing linkage must surface so operators see current state")

	// fakeKratos tracks whether Create was called — re-bootstrap must be
	// fully idempotent (no duplicate Kratos identity created).
	assert.Empty(t, k.lastTraits.Email, "Kratos.CreateIdentityWithPassword must NOT be called on idempotent re-run")
}

func TestBootstrapAdmin_LegacyMode_DoesNotTouchKratos(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()

	res, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@example.com", Password: "strongpass", BcryptCost: testCost,
		// Kratos: nil — legacy mode
	})
	require.NoError(t, err)
	assert.True(t, res.Created)
	assert.Empty(t, res.KratosIdentityID, "legacy bootstrap must NOT populate KratosIdentityID")

	u, err := users.FindByEmail(context.Background(), "admin@example.com")
	require.NoError(t, err)
	assert.Nil(t, u.KratosIdentityID, "panel row's kratos_identity_id must be NULL in legacy mode")
}

// Kratos already holds an identity for this username (stale bootstrap env
// after a hostname change, migration rerun, prior destroy) and no panel
// account uses it. BootstrapAdmin must REPLACE it (delete the orphan, create
// a fresh identity) and link the panel row to the NEW id, never crash-loop the
// panel on every boot and never keep the old identity or its credentials.
// Incident 2026-05-17 (mx): JABALI_BOOTSTRAP_ADMIN_EMAIL=admin@jabali.local
// lingered while the real admin was admin@jabali.com; panel-api exit-1 looped → 502.
func TestBootstrapAdmin_Kratos_ReplacesOrphanIdentity(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	k := &fakeKratos{existedID: "kratos-uuid-pre-existing", replacementID: "kratos-uuid-fresh"}

	res, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@jabali.local", Password: "strongpass", BcryptCost: testCost,
		Kratos: k,
	})
	require.NoError(t, err, "ErrIdentityExisted must be handled, never fatal")
	assert.Equal(t, "kratos-uuid-fresh", res.KratosIdentityID,
		"BootstrapResult must surface the NEW identity id")

	u, ferr := users.FindByEmail(context.Background(), "admin@jabali.local")
	require.NoError(t, ferr, "panel row must be kept + linked, NOT rolled back")
	require.NotNil(t, u.KratosIdentityID)
	assert.Equal(t, "kratos-uuid-fresh", *u.KratosIdentityID, "the holder's id must never be linked")

	require.Equal(t, 1, k.replaceCalls)
	assert.Equal(t, "kratos-uuid-pre-existing", k.replacedHolder)
	assert.Equal(t, u.PasswordHash, k.replacedHash, "the fresh identity gets the new admin's hash")
	assert.Equal(t, "admin@jabali.local", k.replacedTraits.Email)
	assert.True(t, k.replacedTraits.IsAdmin)
}

// An identity another panel account is linked to is never replaced: the
// bootstrap fails, the new row is rolled back and nothing is deleted or linked.
func TestBootstrapAdmin_Kratos_IdentityOwnedByAnotherRowIsRefused(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	users.owners = map[string]*models.User{"kratos-uuid-pre-existing": {ID: "u-other"}}
	k := &fakeKratos{existedID: "kratos-uuid-pre-existing"}

	_, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@jabali.local", Password: "strongpass", BcryptCost: testCost,
		Kratos: k,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "belongs to another account")
	assert.Zero(t, k.replaceCalls, "another account's identity must not be touched")
	assert.False(t, k.deleteCalled, "another account's identity must not be deleted")
	_, ferr := users.FindByEmail(context.Background(), "admin@jabali.local")
	assert.ErrorIs(t, ferr, repository.ErrNotFound, "panel row must be rolled back")
}

func TestBootstrapAdmin_Kratos_ReplaceFailureRollsBackAndLinksNothing(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	k := &fakeKratos{existedID: "kratos-uuid-pre-existing", replaceErr: errors.New("kratos 409 again")}

	_, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@jabali.local", Password: "strongpass", BcryptCost: testCost,
		Kratos: k,
	})
	require.Error(t, err)
	assert.Equal(t, 1, k.replaceCalls, "no retry")
	assert.False(t, k.deleteCalled, "the bootstrap itself deletes nothing")
	_, ferr := users.FindByEmail(context.Background(), "admin@jabali.local")
	assert.ErrorIs(t, ferr, repository.ErrNotFound, "panel row must be rolled back")
}

// The replacement was created by this run, so a failed link deletes it.
func TestBootstrapAdmin_Kratos_ReplacementDeletedWhenLinkFails(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	users.linkErr = errors.New("duplicate kratos_identity_id")
	k := &fakeKratos{existedID: "kratos-uuid-pre-existing", replacementID: "kratos-uuid-fresh"}

	_, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@jabali.local", Password: "strongpass", BcryptCost: testCost,
		Kratos: k,
	})
	require.Error(t, err)
	assert.True(t, k.deleteCalled)
	assert.Equal(t, "kratos-uuid-fresh", k.lastDeleteID, "the new identity is deleted, never the holder's id")
	_, ferr := users.FindByEmail(context.Background(), "admin@jabali.local")
	assert.ErrorIs(t, ferr, repository.ErrNotFound, "panel row must be rolled back")
}

func TestBootstrapAdmin_Kratos_CreatedIdentityDeletedWhenLinkFails(t *testing.T) {
	t.Parallel()
	users := newFakeUserRepo()
	users.linkErr = errors.New("link failed")
	k := &fakeKratos{createdID: "kratos-uuid-new"}

	_, err := auth.BootstrapAdmin(context.Background(), users, auth.BootstrapOptions{
		Email: "admin@example.com", Password: "strongpass", BcryptCost: testCost,
		Kratos: k,
	})
	require.Error(t, err)
	assert.True(t, k.deleteCalled)
	assert.Equal(t, "kratos-uuid-new", k.lastDeleteID)
}
