package userops_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

type resellerOpsRepo struct {
	repository.ResellerRepository
	setReseller   int
	quotaWrites   []models.ResellerQuota
	attachErr     error
	attachIDs     [2]string
	customerCount int64
	allowedCalls  int
}

func (f *resellerOpsRepo) SetIsReseller(context.Context, string, bool) error {
	f.setReseller++
	return nil
}
func (f *resellerOpsRepo) SetQuota(_ context.Context, q models.ResellerQuota) error {
	f.quotaWrites = append(f.quotaWrites, q)
	return nil
}
func (f *resellerOpsRepo) GetQuota(_ context.Context, id string) (models.ResellerQuota, error) {
	return models.ResellerQuota{ResellerID: id}, nil
}
func (f *resellerOpsRepo) AttachCustomer(_ context.Context, resellerID, customerID string) error {
	f.attachIDs = [2]string{resellerID, customerID}
	return f.attachErr
}
func (f *resellerOpsRepo) CountCustomers(context.Context, string) (int64, error) {
	return f.customerCount, nil
}
func (f *resellerOpsRepo) SetAllowedPackages(context.Context, string, []string) error {
	f.allowedCalls++
	return nil
}

type resellerPackageRepo struct {
	repository.PackageRepository
	pkg *models.HostingPackage
}

func (f resellerPackageRepo) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return f.pkg, nil
}

func resellerUser(name string) *models.User { return &models.User{ID: "user-id", Username: &name} }

func TestMakeResellerRefusesAdminCustomerAndMissingUsername(t *testing.T) {
	repo := &resellerOpsRepo{}
	customer := resellerUser("child")
	parent := "parent-id"
	customer.ParentUserID = &parent
	noName := &models.User{ID: "no-name"}
	for _, tc := range []struct {
		user *models.User
		want error
	}{
		{&models.User{IsAdmin: true}, userops.ErrResellerIsAdmin},
		{customer, userops.ErrResellerIsCustomer},
		{noName, userops.ErrResellerNoUsername},
	} {
		err := userops.MakeReseller(context.Background(), userops.Deps{Resellers: repo}, tc.user)
		require.ErrorIs(t, err, tc.want)
	}
	require.Zero(t, repo.setReseller)
	require.Empty(t, repo.quotaWrites)
}

func TestMakeResellerSetsFlagAndZeroQuotaAndIsIdempotent(t *testing.T) {
	repo := &resellerOpsRepo{}
	u := resellerUser("reseller")
	require.NoError(t, userops.MakeReseller(context.Background(), userops.Deps{Resellers: repo}, u))
	require.Equal(t, 1, repo.setReseller)
	require.Equal(t, []models.ResellerQuota{{ResellerID: u.ID}}, repo.quotaWrites)
	u.IsReseller = true
	require.NoError(t, userops.MakeReseller(context.Background(), userops.Deps{Resellers: repo}, u))
	require.Equal(t, 1, repo.setReseller)
	require.Len(t, repo.quotaWrites, 2)
}

func TestAttachCustomerNamesAccountsAndPreservesTypedQuotaError(t *testing.T) {
	repo := &resellerOpsRepo{attachErr: repository.ErrQuotaDisk}
	r, c := resellerUser("zipora"), resellerUser("web1")
	err := userops.AttachCustomer(context.Background(), userops.Deps{Resellers: repo}, r, c)
	require.ErrorIs(t, err, userops.ErrResellerQuotaExceeded)
	require.Contains(t, err.Error(), "zipora")
	require.Contains(t, err.Error(), "web1")
	require.Equal(t, [2]string{r.ID, c.ID}, repo.attachIDs)
}

func TestAttachCustomerNoPackageMessageNamesNextAction(t *testing.T) {
	repo := &resellerOpsRepo{attachErr: repository.ErrCustomerNeedsPackage}
	r, c := resellerUser("zipora"), resellerUser("web1")
	err := userops.AttachCustomer(context.Background(), userops.Deps{Resellers: repo}, r, c)
	require.ErrorIs(t, err, userops.ErrCustomerNeedsPackage)
	require.Contains(t, err.Error(), "web1 has no hosting package")
	require.Contains(t, err.Error(), "jabali reseller show zipora")
}

func TestAttachCustomerOtherFailureIsWrapped(t *testing.T) {
	failure := errors.New("database unavailable")
	repo := &resellerOpsRepo{attachErr: failure}
	err := userops.AttachCustomer(context.Background(), userops.Deps{Resellers: repo}, resellerUser("r"), resellerUser("c"))
	require.ErrorIs(t, err, failure)
}

func TestSetResellerPackagesRefusesUnlimitedPackage(t *testing.T) {
	repo := &resellerOpsRepo{}
	r := resellerUser("zipora")
	r.IsReseller = true
	deps := userops.Deps{Resellers: repo, Packages: resellerPackageRepo{pkg: &models.HostingPackage{ID: "p", Name: "unlimited", DiskQuotaMB: 10}}}
	err := userops.SetResellerPackages(context.Background(), deps, r, []string{"p"})
	require.ErrorIs(t, err, userops.ErrResellerPackageUnlimited)
	require.Zero(t, repo.allowedCalls)
}

type deleteUserRepo struct{ repository.UserRepository }

func TestDeleteCascadeRefusesResellerBeforeAnyTeardown(t *testing.T) {
	repo := &resellerOpsRepo{customerCount: 2}
	u := resellerUser("zipora")
	u.IsReseller = true
	err := userops.DeleteCascade(context.Background(), userops.Deps{Users: deleteUserRepo{}, Resellers: repo}, userops.DeleteDeps{}, u, "cli")
	require.ErrorIs(t, err, userops.ErrResellerHasCustomers)
	require.Contains(t, err.Error(), "zipora")
}
