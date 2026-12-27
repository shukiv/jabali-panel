package userops_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// Reseller packages P1b: the one ownership check, and the lifecycle rules
// that keep a customer from being stranded on a reseller's own package.

const (
	ownerResellerID = "01RESELLERZIPORA0000000000"
	otherResellerID = "01RESELLEROTHER00000000000"
	ownedPackageID  = "01PKGOWNEDBYZIPORA00000000"
	adminPackageID  = "01PKGADMIN0000000000000000"
)

type ownerUsers struct {
	repository.UserRepository
	byID      map[string]*models.User
	createErr error
	updateErr error
	created   int
	updated   int
	pkgWrites int
	deleted   int
	log       *[]string
}

// SetSuspended writes the flag and reason on the fixture row, as the
// repository does (an unsuspend clears the reason).
func (f *ownerUsers) SetSuspended(_ context.Context, id string, suspended bool, reason string) error {
	if f.log != nil {
		if suspended {
			*f.log = append(*f.log, "suspend: "+reason)
		} else {
			*f.log = append(*f.log, "unsuspend")
		}
	}
	u, ok := f.byID[id]
	if !ok {
		return repository.ErrNotFound
	}
	u.Suspended = suspended
	u.SuspendReason = ""
	if suspended {
		u.SuspendReason = reason
	}
	return nil
}

func (f *ownerUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if u, ok := f.byID[id]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}
func (f *ownerUsers) Create(context.Context, *models.User) error {
	f.created++
	return f.createErr
}
func (f *ownerUsers) Update(context.Context, *models.User) error {
	f.updated++
	return f.updateErr
}
func (f *ownerUsers) SetPackageID(_ context.Context, id string, packageID *string) error {
	f.pkgWrites++
	if f.updateErr != nil {
		return f.updateErr
	}
	if u, ok := f.byID[id]; ok {
		u.PackageID = packageID
	}
	return nil
}
func (f *ownerUsers) Delete(context.Context, string) error {
	f.deleted++
	if f.log != nil {
		*f.log = append(*f.log, "delete user row")
	}
	return nil
}

type ownerPackages struct {
	repository.PackageRepository
	byID map[string]*models.HostingPackage
}

func (f ownerPackages) FindByID(_ context.Context, id string) (*models.HostingPackage, error) {
	if p, ok := f.byID[id]; ok {
		return p, nil
	}
	return nil, repository.ErrNotFound
}

type ownerResellers struct {
	repository.ResellerRepository
	createCustomer int
	setPackage     int
	setParent      int
	setParentErr   error
	setIsReseller  int
	unmake         int
	unmakeErr      error
	dropped        int
	dropErr        error
	allowed        int
	log            *[]string
	// customerCounts answers CountCustomers call by call; past its end the
	// answer is 0.
	customerCounts []int64
	counted        int
}

func (f *ownerResellers) CreateCustomer(context.Context, string, *models.User) error {
	f.createCustomer++
	return nil
}
func (f *ownerResellers) SetCustomerPackage(context.Context, string, *string) error {
	f.setPackage++
	return nil
}
func (f *ownerResellers) SetParent(context.Context, string, *string) error {
	f.setParent++
	return f.setParentErr
}
func (f *ownerResellers) SetIsReseller(context.Context, string, bool) error {
	f.setIsReseller++
	return nil
}
func (f *ownerResellers) CountCustomers(context.Context, string) (int64, error) {
	f.counted++
	if f.log != nil {
		*f.log = append(*f.log, "count customers")
	}
	if f.counted <= len(f.customerCounts) {
		return f.customerCounts[f.counted-1], nil
	}
	return 0, nil
}
func (f *ownerResellers) UnmakeReseller(context.Context, string) error {
	f.unmake++
	return f.unmakeErr
}
func (f *ownerResellers) DeleteOwnedPackages(context.Context, string) error {
	f.dropped++
	if f.log != nil {
		*f.log = append(*f.log, "delete own packages")
	}
	return f.dropErr
}
func (f *ownerResellers) SetAllowedPackages(context.Context, string, []string) error {
	f.allowed++
	return nil
}

func ownerStr(s string) *string { return &s }

func ownerFixture() (*ownerUsers, ownerPackages, *ownerResellers) {
	owner, other := ownerResellerID, otherResellerID
	users := &ownerUsers{byID: map[string]*models.User{
		ownerResellerID: {ID: ownerResellerID, Username: ownerStr("zipora"), IsReseller: true},
		otherResellerID: {ID: otherResellerID, Username: ownerStr("other"), IsReseller: true},
		"cust-of-other": {ID: "cust-of-other", Username: ownerStr("web9"), ParentUserID: &other},
		"cust-of-owner": {ID: "cust-of-owner", Username: ownerStr("web1"), ParentUserID: &owner, PackageID: ownerStr(ownedPackageID)},
		"plain":         {ID: "plain", Username: ownerStr("solo")},
	}}
	pkgs := ownerPackages{byID: map[string]*models.HostingPackage{
		ownedPackageID: {ID: ownedPackageID, Name: "Zipora Small", OwnerResellerID: &owner, BasePackageID: ownerStr(adminPackageID), DiskQuotaMB: 10, BandwidthQuotaMB: 10},
		adminPackageID: {ID: adminPackageID, Name: "Tier 1", DiskQuotaMB: 10, BandwidthQuotaMB: 10},
	}}
	return users, pkgs, &ownerResellers{}
}

// requireOwnerMismatch: the typed error, a message that names the package and
// the reseller's username, and no id anywhere in it.
func requireOwnerMismatch(t *testing.T, err error) {
	t.Helper()
	require.ErrorIs(t, err, userops.ErrPackageOwnerMismatch)
	require.Contains(t, err.Error(), `"Zipora Small"`)
	require.Contains(t, err.Error(), `"zipora"`)
	require.NotContains(t, err.Error(), ownerResellerID)
	require.NotContains(t, err.Error(), ownedPackageID)
}

func TestCheckPackageOwner(t *testing.T) {
	users, pkgs, _ := ownerFixture()
	d := userops.Deps{Users: users, Packages: pkgs}
	ctx := context.Background()
	owner, other := ownerResellerID, otherResellerID

	require.NoError(t, userops.CheckPackageOwner(ctx, d, adminPackageID, nil), "an admin package goes to anyone")
	require.NoError(t, userops.CheckPackageOwner(ctx, d, adminPackageID, &other))
	require.NoError(t, userops.CheckPackageOwner(ctx, d, ownedPackageID, &owner), "the owner's own customer")
	require.NoError(t, userops.CheckPackageOwner(ctx, d, "01MISSING00000000000000000", nil), "a missing package is ValidatePackage's answer")
	require.NoError(t, userops.CheckPackageOwner(ctx, d, "", nil))

	requireOwnerMismatch(t, userops.CheckPackageOwner(ctx, d, ownedPackageID, nil))
	requireOwnerMismatch(t, userops.CheckPackageOwner(ctx, d, ownedPackageID, &other))

	// The reseller's row is gone: still refused, still no id in the message.
	delete(users.byID, ownerResellerID)
	err := userops.CheckPackageOwner(ctx, d, ownedPackageID, nil)
	require.ErrorIs(t, err, userops.ErrPackageOwnerMismatch)
	require.NotContains(t, err.Error(), ownerResellerID)
}

func TestCheckPackageOwnerRequiresPackageRepositoryWhenPackageIsSet(t *testing.T) {
	err := userops.CheckPackageOwner(context.Background(), userops.Deps{}, ownedPackageID, nil)
	require.ErrorIs(t, err, userops.ErrDeps)
}

// userops.Create is the write path of the admin user create, the automation
// create, the migration auto-create and the restore-from-upload create: each
// passes no reseller, so a reseller's own package is refused before any row.
func TestCreateRefusesAResellersOwnPackageBeforeAnyWrite(t *testing.T) {
	users, pkgs, resellers := ownerFixture()
	d := userops.Deps{Users: users, Packages: pkgs, Resellers: resellers, BcryptCost: 4}
	pkg := ownedPackageID

	_, err := userops.Create(context.Background(), d, userops.CreateInput{Username: ownerStr("newacct"), Password: "long-enough-password", PackageID: &pkg})
	requireOwnerMismatch(t, err)

	// Another reseller creating a customer on it.
	_, err = userops.Create(context.Background(), d, userops.CreateInput{Username: ownerStr("newacct"), Password: "long-enough-password", PackageID: &pkg, ResellerID: otherResellerID})
	requireOwnerMismatch(t, err)

	require.Zero(t, users.created, "no user row")
	require.Zero(t, resellers.createCustomer, "no customer row")

	// The owner's own customer passes the check and reaches the repository.
	_, err = userops.Create(context.Background(), d, userops.CreateInput{Username: ownerStr("newacct"), Password: "long-enough-password", PackageID: &pkg, ResellerID: ownerResellerID, SkipProvision: true})
	require.NoError(t, err)
	require.Equal(t, 1, resellers.createCustomer)
}

// userops.SetPackage is the write path of the admin user update and of the
// automation PUT /users/:id/package.
func TestSetPackageRefusesAResellersOwnPackageBeforeAnyWrite(t *testing.T) {
	users, pkgs, resellers := ownerFixture()
	d := userops.Deps{Users: users, Packages: pkgs, Resellers: resellers}
	pkg := ownedPackageID

	requireOwnerMismatch(t, userops.SetPackage(context.Background(), d, users.byID["plain"], &pkg, nil))
	requireOwnerMismatch(t, userops.SetPackage(context.Background(), d, users.byID["cust-of-other"], &pkg, nil))
	require.Zero(t, users.updated)
	require.Zero(t, users.pkgWrites)
	require.Zero(t, resellers.setPackage)
	require.Nil(t, users.byID["plain"].PackageID, "the account's package is untouched")

	require.NoError(t, userops.SetPackage(context.Background(), d, users.byID["cust-of-owner"], &pkg, nil))
	require.Equal(t, 1, resellers.setPackage)
}

// SetPackage writes the package column alone: the full-row Update, which would
// put every other in-memory value back over a newer one, is never called.
func TestSetPackageWritesOnlyThePackageColumn(t *testing.T) {
	users, pkgs, _ := ownerFixture()
	d := userops.Deps{Users: users, Packages: pkgs}
	pkg := adminPackageID
	require.NoError(t, userops.SetPackage(context.Background(), d, users.byID["plain"], &pkg, nil))
	require.Equal(t, 1, users.pkgWrites)
	require.Zero(t, users.updated)
	require.Equal(t, &pkg, users.byID["plain"].PackageID)
}

// The users trigger (migration 000374) is the backstop: its translated error
// keeps its type through Create and SetPackage, so handlers answer 409, not 500.
func TestTriggerRefusalKeepsItsTypeThroughCreateAndSetPackage(t *testing.T) {
	users, pkgs, _ := ownerFixture()
	users.createErr = repository.ErrPackageOwnerMismatch
	users.updateErr = repository.ErrPackageOwnerMismatch
	d := userops.Deps{Users: users, Packages: pkgs, BcryptCost: 4}
	pkg := adminPackageID

	_, err := userops.Create(context.Background(), d, userops.CreateInput{Username: ownerStr("newacct"), Password: "long-enough-password", PackageID: &pkg})
	require.ErrorIs(t, err, userops.ErrPackageOwnerMismatch)
	require.NotErrorIs(t, err, userops.ErrInternal)

	err = userops.SetPackage(context.Background(), d, users.byID["plain"], &pkg, nil)
	require.ErrorIs(t, err, userops.ErrPackageOwnerMismatch)
	require.NotErrorIs(t, err, userops.ErrInternal)
}

func TestSetResellerPackagesRefusesAResellersOwnPackage(t *testing.T) {
	users, pkgs, resellers := ownerFixture()
	err := userops.SetResellerPackages(context.Background(), userops.Deps{Resellers: resellers, Packages: pkgs}, users.byID[otherResellerID], []string{adminPackageID, ownedPackageID})
	require.ErrorIs(t, err, userops.ErrResellerOwnedPackage)
	require.Contains(t, err.Error(), `"Zipora Small"`)
	require.Zero(t, resellers.allowed)
}

func TestDetachCustomerRefusedWhileOnItsResellersPackage(t *testing.T) {
	users, pkgs, resellers := ownerFixture()
	d := userops.Deps{Resellers: resellers, Packages: pkgs}

	err := userops.DetachCustomer(context.Background(), d, users.byID["cust-of-owner"])
	require.ErrorIs(t, err, userops.ErrCustomerOnResellerPackage)
	require.Contains(t, err.Error(), "move the account to an admin package first")
	require.Contains(t, err.Error(), "web1")
	require.Zero(t, resellers.setParent, "the parent is not cleared")

	// On an admin package the customer detaches.
	users.byID["cust-of-owner"].PackageID = ownerStr(adminPackageID)
	require.NoError(t, userops.DetachCustomer(context.Background(), d, users.byID["cust-of-owner"]))
	require.Equal(t, 1, resellers.setParent)

	// The trigger refuses a detach that raced a package change: same answer.
	resellers.setParentErr = repository.ErrPackageOwnerMismatch
	err = userops.DetachCustomer(context.Background(), d, users.byID["cust-of-owner"])
	require.ErrorIs(t, err, userops.ErrCustomerOnResellerPackage)
	require.Contains(t, err.Error(), "move the account to an admin package first")
}

func TestUnmakeResellerDeletesItsPackagesInOneRepositoryCall(t *testing.T) {
	users, _, resellers := ownerFixture()
	r := users.byID[ownerResellerID]

	require.NoError(t, userops.UnmakeReseller(context.Background(), userops.Deps{Resellers: resellers}, r))
	require.Equal(t, 1, resellers.unmake, "one transaction clears the flag and deletes the packages")
	require.Zero(t, resellers.setIsReseller, "the flag is never cleared apart from the packages")

	resellers.unmakeErr = &repository.PackageInUseError{Users: 2}
	err := userops.UnmakeReseller(context.Background(), userops.Deps{Resellers: resellers}, r)
	require.ErrorIs(t, err, userops.ErrResellerPackageInUse)
	require.Contains(t, err.Error(), "zipora")
	require.Contains(t, err.Error(), "move them to an admin package first")

	resellers.unmakeErr = repository.ErrResellerHasCustomers
	require.ErrorIs(t, userops.UnmakeReseller(context.Background(), userops.Deps{Resellers: resellers}, r), userops.ErrResellerHasCustomers)
}

type orderedDomains struct {
	repository.DomainRepository
	log *[]string
}

func (f orderedDomains) ListByUserID(context.Context, string, repository.ListOptions) ([]models.Domain, int64, error) {
	*f.log = append(*f.log, "list domains")
	return nil, 0, nil
}

// Deleting a reseller account deletes its own packages first: their owner
// foreign key is RESTRICT, so a package left behind would fail the row delete
// after the teardown.
func TestDeleteCascadeDeletesAResellersPackagesBeforeAnyTeardown(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	r := users.byID[ownerResellerID]
	d := userops.Deps{Users: users, Resellers: resellers, Domains: orderedDomains{log: &log}}

	require.NoError(t, userops.DeleteCascade(context.Background(), d, userops.DeleteDeps{}, r, "cli"))
	require.Equal(t, []string{
		"count customers", "suspend: account delete in progress", "count customers",
		"delete own packages", "list domains", "delete own packages", "delete user row",
	}, log, "the reseller is suspended after the first count and before its packages and any teardown")
}

// A reseller with customers is refused and left as it was: not suspended.
func TestDeleteCascadeRefusesAResellerWithCustomersAndDoesNotSuspendIt(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	resellers.customerCounts = []int64{1}
	r := users.byID[ownerResellerID]

	err := userops.DeleteCascade(context.Background(), userops.Deps{Users: users, Resellers: resellers}, userops.DeleteDeps{}, r, "cli")
	require.ErrorIs(t, err, userops.ErrResellerHasCustomers)
	require.Equal(t, []string{"count customers"}, log)
	require.False(t, r.Suspended)
	require.Zero(t, users.deleted)
}

// An already-suspended reseller with customers is refused and stays
// suspended, with its reason.
func TestDeleteCascadeRefusesASuspendedResellerWithCustomersAndKeepsItSuspended(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	resellers.customerCounts = []int64{1}
	r := users.byID[ownerResellerID]
	r.Suspended, r.SuspendReason = true, "unpaid invoice"

	err := userops.DeleteCascade(context.Background(), userops.Deps{Users: users, Resellers: resellers}, userops.DeleteDeps{}, r, "cli")
	require.ErrorIs(t, err, userops.ErrResellerHasCustomers)
	require.Equal(t, []string{"count customers"}, log)
	require.True(t, r.Suspended)
	require.Equal(t, "unpaid invoice", r.SuspendReason)
}

// An already-suspended reseller without customers is deleted without a
// second suspend, which would replace its reason.
func TestDeleteCascadeDoesNotSuspendAnAlreadySuspendedResellerAgain(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	r := users.byID[ownerResellerID]
	r.Suspended, r.SuspendReason = true, "unpaid invoice"

	require.NoError(t, userops.DeleteCascade(context.Background(), userops.Deps{Users: users, Resellers: resellers, Domains: orderedDomains{log: &log}}, userops.DeleteDeps{}, r, "cli"))
	require.Equal(t, []string{"count customers", "count customers", "delete own packages", "list domains", "delete own packages", "delete user row"}, log)
}

// A customer attached to an already-suspended reseller between the two
// counts: refused, and the suspension that was there before stays.
func TestDeleteCascadeCountsAgainForAnAlreadySuspendedReseller(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	resellers.customerCounts = []int64{0, 1}
	r := users.byID[ownerResellerID]
	r.Suspended, r.SuspendReason = true, "unpaid invoice"

	err := userops.DeleteCascade(context.Background(), userops.Deps{Users: users, Resellers: resellers}, userops.DeleteDeps{}, r, "cli")
	require.ErrorIs(t, err, userops.ErrResellerHasCustomers)
	require.Equal(t, []string{"count customers", "count customers"}, log)
	require.True(t, r.Suspended)
	require.Equal(t, "unpaid invoice", r.SuspendReason)
	require.Zero(t, resellers.dropped)
}

// A customer created between the first count and the suspend: the delete is
// refused and the flag this call set is cleared.
func TestDeleteCascadeClearsItsSuspendWhenACustomerAppeared(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	resellers.customerCounts = []int64{0, 1}
	r := users.byID[ownerResellerID]

	err := userops.DeleteCascade(context.Background(), userops.Deps{Users: users, Resellers: resellers}, userops.DeleteDeps{}, r, "cli")
	require.ErrorIs(t, err, userops.ErrResellerHasCustomers)
	require.Equal(t, []string{"count customers", "suspend: account delete in progress", "count customers", "unsuspend"}, log)
	require.False(t, r.Suspended)
	require.Zero(t, resellers.dropped)
	require.Zero(t, users.deleted)
}

// A delete that fails after the suspend says the account stays suspended.
func TestDeleteCascadeFailureAfterTheSuspendSaysTheAccountStaysSuspended(t *testing.T) {
	users, _, resellers := ownerFixture()
	resellers.dropErr = &repository.PackageInUseError{Users: 1}
	r := users.byID[ownerResellerID]

	err := userops.DeleteCascade(context.Background(), userops.Deps{Users: users, Resellers: resellers}, userops.DeleteDeps{}, r, "cli")
	require.ErrorIs(t, err, userops.ErrResellerPackageInUse)
	require.Contains(t, err.Error(), "stays suspended")
	require.True(t, r.Suspended)
}

// A plain account is never suspended by its delete.
func TestDeleteCascadeDoesNotSuspendAPlainAccount(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	require.NoError(t, userops.DeleteCascade(context.Background(), userops.Deps{Users: users, Resellers: resellers, Domains: orderedDomains{log: &log}}, userops.DeleteDeps{}, users.byID["plain"], "cli"))
	require.Equal(t, []string{"delete own packages", "list domains", "delete own packages", "delete user row"}, log)
}

func TestDeleteCascadeRefusedWhileAResellerPackageIsInUse(t *testing.T) {
	users, _, resellers := ownerFixture()
	var log []string
	users.log, resellers.log = &log, &log
	resellers.dropErr = &repository.PackageInUseError{Users: 1}
	r := users.byID[ownerResellerID]
	d := userops.Deps{Users: users, Resellers: resellers, Domains: orderedDomains{log: &log}}

	err := userops.DeleteCascade(context.Background(), d, userops.DeleteDeps{}, r, "cli")
	require.ErrorIs(t, err, userops.ErrResellerPackageInUse)
	require.Equal(t, []string{"count customers", "suspend: account delete in progress", "count customers", "delete own packages"}, log, "nothing is torn down and the row stays")
	require.Zero(t, users.deleted)
}

// A reseller delete without the reseller repository is refused up front
// rather than torn down and then failed on the foreign key.
func TestDeleteCascadeRefusesAResellerWithoutTheResellerRepository(t *testing.T) {
	users, _, _ := ownerFixture()
	err := userops.DeleteCascade(context.Background(), userops.Deps{Users: users}, userops.DeleteDeps{}, users.byID[ownerResellerID], "cli")
	require.ErrorIs(t, err, userops.ErrDeps)
	require.Zero(t, users.deleted)
}
