package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Reseller packages P1b: the CLI's package lookups are admin lookups. A
// reseller's own package is refused by ID and never matched by name.

const (
	cliOwnedPkgID = "01CLIOWNEDPKG0000000000000"
	cliAdminPkgID = "01CLIADMINPKG0000000000000"
)

// cliPackages holds an admin package and a reseller package with the SAME
// name. FindByName matches admin packages only, as the real repository does.
type cliPackages struct{ repository.PackageRepository }

func (cliPackages) rows() []*models.HostingPackage {
	owner, base := "01CLIRESELLER0000000000000", cliAdminPkgID
	return []*models.HostingPackage{
		{ID: cliOwnedPkgID, Name: "Small", OwnerResellerID: &owner, BasePackageID: &base},
		{ID: cliAdminPkgID, Name: "Small"},
	}
}
func (c cliPackages) FindByID(_ context.Context, id string) (*models.HostingPackage, error) {
	for _, p := range c.rows() {
		if p.ID == id {
			return p, nil
		}
	}
	return nil, repository.ErrNotFound
}
func (c cliPackages) FindByName(_ context.Context, name string) (*models.HostingPackage, error) {
	for _, p := range c.rows() {
		if p.Name == name && p.OwnerResellerID == nil {
			return p, nil
		}
	}
	return nil, repository.ErrNotFound
}

func TestResolvePackage_RefusesAResellerPackageByIDAndNeverMatchesItByName(t *testing.T) {
	ctx := context.Background()
	for name, resolve := range map[string]func(context.Context, repository.PackageRepository, string) (*models.HostingPackage, error){
		"resolvePackage":         resolvePackage,
		"resolveResellerPackage": resolveResellerPackage,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := resolve(ctx, cliPackages{}, cliOwnedPkgID)
			require.ErrorContains(t, err, "belongs to a reseller")
			require.ErrorContains(t, err, `"Small"`)
			require.NotContains(t, err.Error(), cliOwnedPkgID, "the message names the package, never its id")

			p, err := resolve(ctx, cliPackages{}, "Small")
			require.NoError(t, err)
			require.Equal(t, cliAdminPkgID, p.ID, "the name resolves to the admin package")

			p, err = resolve(ctx, cliPackages{}, cliAdminPkgID)
			require.NoError(t, err)
			require.Nil(t, p.OwnerResellerID)
		})
	}
}

// The default package for migrations resolves through resolvePackage, so the
// settings command refuses a reseller's own package too.
func TestSettingsDefaultPackage_RefusesAResellerPackage(t *testing.T) {
	orig := lookupSettingsPackage
	t.Cleanup(func() { lookupSettingsPackage = orig })
	lookupSettingsPackage = func(ctx context.Context, v string) (*models.HostingPackage, error) {
		return resolvePackage(ctx, cliPackages{}, v)
	}
	s := &models.ServerSettings{}
	err := settableKeys["default_package"].apply(s, cliOwnedPkgID)
	require.ErrorContains(t, err, "belongs to a reseller")
	require.Nil(t, s.DefaultPackageID)

	require.NoError(t, settableKeys["default_package"].apply(s, cliAdminPkgID))
	require.Equal(t, cliAdminPkgID, *s.DefaultPackageID)
}
