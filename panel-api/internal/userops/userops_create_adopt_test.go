package userops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// adoptUsers is createUsers plus the link and rollback writes Create makes
// when Kratos is wired.
type adoptUsers struct {
	createUsers
	linked  string
	deleted bool
	linkErr error
	// owners maps a Kratos identity id to the panel user linked to it.
	owners map[string]*models.User
}

type adoptPackages struct{ repository.PackageRepository }

func (adoptPackages) FindByID(_ context.Context, id string) (*models.HostingPackage, error) {
	return &models.HostingPackage{ID: id, Name: "Tier 1"}, nil
}

func (f *adoptUsers) FindByKratosIdentityID(_ context.Context, identityID string) (*models.User, error) {
	if u, ok := f.owners[identityID]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

func (f *adoptUsers) LinkKratosIdentity(_ context.Context, _ string, identityID string) error {
	if f.linkErr != nil {
		return f.linkErr
	}
	f.linked = identityID
	return nil
}
func (f *adoptUsers) Delete(context.Context, string) error {
	f.deleted = true
	return nil
}

type resellerCreateFake struct {
	repository.ResellerRepository
	created *models.User
	err     error
}

func (f *resellerCreateFake) CreateCustomer(_ context.Context, resellerID string, u *models.User) error {
	if f.err != nil {
		return f.err
	}
	u.ParentUserID = &resellerID
	f.created = u
	return nil
}

// fakeKratosAdmin answers like Kratos when an identity for the username
// already exists: the first create → 409, list → that identity (existing-1),
// DELETE → recorded, the second create → 201 (new-1). events is the ordered
// request log ("POST", "DELETE <id>").
type fakeKratosAdmin struct {
	mu     sync.Mutex
	events []string
	posts  int
	// freshCreate makes the very first create succeed (no conflict).
	freshCreate bool
	// secondCode overrides the answer to the create after the delete (201).
	secondCode int
	// deleteCode overrides the answer to DELETE /admin/identities/<id> (204).
	deleteCode int
	// patched is set if any PATCH arrives: nothing is adopted any more.
	patched bool
}

func (k *fakeKratosAdmin) deletes() []string {
	var out []string
	for _, e := range k.events {
		if strings.HasPrefix(e, "DELETE ") {
			out = append(out, strings.TrimPrefix(e, "DELETE "))
		}
	}
	return out
}

func (k *fakeKratosAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/admin/identities":
		k.events = append(k.events, "POST")
		k.posts++
		switch {
		case k.posts == 1 && k.freshCreate:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"new-1"}`))
		case k.posts == 1:
			w.WriteHeader(http.StatusConflict)
		default:
			code := k.secondCode
			if code == 0 {
				code = http.StatusCreated
			}
			w.WriteHeader(code)
			if code == http.StatusCreated {
				_, _ = w.Write([]byte(`{"id":"new-1"}`))
			}
		}
	case r.Method == http.MethodGet && r.URL.Path == "/admin/identities":
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "existing-1", "traits": map[string]any{"email": "carol@example.com", "username": "carol"}}})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/admin/identities/"):
		k.events = append(k.events, "DELETE "+strings.TrimPrefix(r.URL.Path, "/admin/identities/"))
		code := k.deleteCode
		if code == 0 {
			code = http.StatusNoContent
		}
		w.WriteHeader(code)
	case r.Method == http.MethodPatch:
		k.patched = true
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func adoptCreate(t *testing.T, k *fakeKratosAdmin, users *adoptUsers) (*adoptUsers, *CreateResult, error) {
	t.Helper()
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)
	name := "carol"
	res, err := Create(context.Background(), Deps{
		Users: users, BcryptCost: 4, KratosClient: kratosclient.NewClient(srv.URL, srv.URL),
	}, CreateInput{Email: "carol@example.com", Password: "Str0ng-pass-1", Username: &name, IsAdmin: true})
	return users, res, err
}

// When Kratos already has an identity for the new account's username and no
// panel account uses it, Create deletes that orphan (with all its credentials
// and sessions) and creates a fresh identity: the row links to the NEW id.
func TestCreate_OrphanHolderIsReplacedByAFreshIdentity(t *testing.T) {
	k := &fakeKratosAdmin{}
	users, _, err := adoptCreate(t, k, &adoptUsers{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := strings.Join(k.events, ","); got != "POST,DELETE existing-1,POST" {
		t.Fatalf("requests = %s, want POST,DELETE existing-1,POST", got)
	}
	if users.linked != "new-1" {
		t.Fatalf("linked %q, want the new identity (never the holder)", users.linked)
	}
	if k.patched {
		t.Fatal("the orphan was patched: nothing may be adopted")
	}
}

// A second conflict is a failure: nothing linked, no second delete, row rolled back.
func TestCreate_SecondConflictAfterReplaceFailsWithoutRetry(t *testing.T) {
	k := &fakeKratosAdmin{secondCode: http.StatusConflict}
	users, _, err := adoptCreate(t, k, &adoptUsers{})
	if err == nil {
		t.Fatal("create succeeded although the second create conflicted")
	}
	if users.linked != "" || !users.deleted {
		t.Fatalf("linked=%q deleted=%v, want nothing linked and the row rolled back", users.linked, users.deleted)
	}
	if d := k.deletes(); len(d) != 1 || k.posts != 2 {
		t.Fatalf("deletes=%v posts=%d, want one delete and two creates", d, k.posts)
	}
}

func TestCreate_HolderDeleteFailureMakesNoCreate(t *testing.T) {
	k := &fakeKratosAdmin{deleteCode: http.StatusInternalServerError}
	users, _, err := adoptCreate(t, k, &adoptUsers{})
	if err == nil {
		t.Fatal("create succeeded although the holder could not be deleted")
	}
	if k.posts != 1 {
		t.Fatalf("creates = %d, want only the first (conflicting) one", k.posts)
	}
	if users.linked != "" || !users.deleted {
		t.Fatalf("linked=%q deleted=%v, want nothing linked and the row rolled back", users.linked, users.deleted)
	}
}

// The holder can be another panel account's (its panel email changed, its
// Kratos traits didn't). Replacing it would delete that account's sign-in:
// the create fails without a single DELETE.
func TestCreate_HolderLinkedToAnotherAccountIsNotDeleted(t *testing.T) {
	k := &fakeKratosAdmin{}
	users, _, err := adoptCreate(t, k, &adoptUsers{owners: map[string]*models.User{"existing-1": {ID: "u-other"}}})
	if err == nil {
		t.Fatal("create succeeded on another account's sign-in identity")
	}
	if d := k.deletes(); len(d) != 0 || k.patched {
		t.Fatalf("the other account's identity was touched: deletes=%v patched=%v", d, k.patched)
	}
	if !users.deleted || users.linked != "" {
		t.Fatalf("deleted=%v linked=%q, want the panel row rolled back and nothing linked", users.deleted, users.linked)
	}
}

// The replacement was created by this run, so a failed link deletes it.
func TestCreate_ReplacementIsDeletedWhenLinkFails(t *testing.T) {
	k := &fakeKratosAdmin{}
	users, _, err := adoptCreate(t, k, &adoptUsers{linkErr: errors.New("duplicate kratos_identity_id")})
	if err == nil {
		t.Fatal("create succeeded although the link failed")
	}
	if d := k.deletes(); len(d) != 2 || d[0] != "existing-1" || d[1] != "new-1" {
		t.Fatalf("deletes = %v, want [existing-1 new-1]", d)
	}
	if !users.deleted {
		t.Fatal("panel row not rolled back")
	}
}

func TestCreate_CreatedIdentityIsDeletedWhenLinkFails(t *testing.T) {
	k := &fakeKratosAdmin{freshCreate: true}
	users, _, err := adoptCreate(t, k, &adoptUsers{linkErr: errors.New("link failed")})
	if err == nil {
		t.Fatal("create succeeded although the link failed")
	}
	if d := k.deletes(); len(d) != 1 || d[0] != "new-1" {
		t.Fatalf("deletes = %v, want [new-1]", d)
	}
	if !users.deleted {
		t.Fatal("panel row not rolled back")
	}
}

func TestCreate_ResellerRefusesExistingIdentityWithoutChangingIt(t *testing.T) {
	k := &fakeKratosAdmin{}
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)
	users := &adoptUsers{}
	resellers := &resellerCreateFake{}
	name, packageID := "carol", "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	_, err := Create(context.Background(), Deps{Users: users, Packages: adoptPackages{}, Resellers: resellers, BcryptCost: 4, KratosClient: kratosclient.NewClient(srv.URL, srv.URL)}, CreateInput{
		Email: "carol@example.com", Password: "Str0ng-pass-1", Username: &name, PackageID: &packageID, ResellerID: "01ARZ3NDEKTSV4RRFFQ69G5FAA",
	})
	if !errors.Is(err, ErrIdentityExists) {
		t.Fatalf("err=%v, want ErrIdentityExists", err)
	}
	if !users.deleted || users.linked != "" || len(k.deletes()) != 0 || k.patched {
		t.Fatalf("deleted=%v linked=%q deletes=%v; must roll back without touching identity", users.deleted, users.linked, k.deletes())
	}
	if resellers.created == nil || resellers.created.ParentUserID == nil || *resellers.created.ParentUserID != "01ARZ3NDEKTSV4RRFFQ69G5FAA" {
		t.Fatalf("customer row not created with reseller parent: %+v", resellers.created)
	}
}

func TestCreate_ResellerCreatesCustomerAndProvisions(t *testing.T) {
	users := &adoptUsers{}
	resellers := &resellerCreateFake{}
	agent := &syncAgent{}
	name, packageID := "carol", "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	resellerID := "01ARZ3NDEKTSV4RRFFQ69G5FAA"
	_, err := Create(context.Background(), Deps{Users: users, Packages: adoptPackages{}, Resellers: resellers, Agent: agent, BcryptCost: 4}, CreateInput{
		Email: "carol@example.com", Password: "Str0ng-pass-1", Username: &name, PackageID: &packageID, ResellerID: resellerID,
	})
	if err != nil {
		t.Fatalf("create reseller customer: %v", err)
	}
	if resellers.created == nil || resellers.created.ParentUserID == nil || *resellers.created.ParentUserID != resellerID {
		t.Fatalf("created customer=%+v", resellers.created)
	}
	if !agent.called("user.create") {
		t.Fatal("reseller customer creation must run normal OS provisioning")
	}
}

func TestCreate_ResellerDuplicateUsernameMapsLikeUserCreate(t *testing.T) {
	users := &adoptUsers{}
	resellers := &resellerCreateFake{err: errors.New("Error 1062 (23000): Duplicate entry 'carol' for key 'users.username'")}
	name, packageID := "carol", "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	_, err := Create(context.Background(), Deps{Users: users, Packages: adoptPackages{}, Resellers: resellers, BcryptCost: 4}, CreateInput{
		Email: "carol@example.com", Password: "Str0ng-pass-1", Username: &name, PackageID: &packageID, ResellerID: "01ARZ3NDEKTSV4RRFFQ69G5FAA",
	})
	if !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("duplicate reseller username err=%v, want ErrUsernameTaken", err)
	}
}
