package main

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

type resellerPackageLookup struct{ repository.PackageRepository }

func (resellerPackageLookup) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return nil, repository.ErrNotFound
}
func (resellerPackageLookup) FindByName(_ context.Context, name string) (*models.HostingPackage, error) {
	if name == "basic" {
		return &models.HostingPackage{ID: "package-id", Name: name}, nil
	}
	return nil, repository.ErrNotFound
}

func TestResellerCommandTreeAndArgs(t *testing.T) {
	cmd := newResellerCmd()
	want := []string{"make", "unmake", "quota", "packages", "attach", "detach", "show", "list"}
	got := make(map[string]*cobra.Command)
	for _, child := range cmd.Commands() {
		got[child.Name()] = child
	}
	for _, name := range want {
		require.Contains(t, got, name)
	}
	require.Len(t, got, len(want))

	for _, tc := range []struct {
		name  string
		args  []string
		valid bool
	}{
		{"make missing username", nil, false}, {"make one username", []string{"reseller"}, true},
		{"quota missing flags positional", []string{"reseller"}, true},
		{"attach requires account", []string{"reseller"}, false}, {"attach one account", []string{"reseller", "customer"}, true},
		{"detach one account", []string{"customer"}, true}, {"show one reseller", []string{"reseller"}, true}, {"list no args", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c *cobra.Command
			switch tc.name {
			case "make missing username", "make one username":
				c = got["make"]
			case "quota missing flags positional":
				c = got["quota"]
			case "attach requires account", "attach one account":
				c = got["attach"]
			case "detach one account":
				c = got["detach"]
			case "show one reseller":
				c = got["show"]
			default:
				c = got["list"]
			}
			err := c.Args(c, tc.args)
			require.Equal(t, tc.valid, err == nil)
		})
	}
	require.False(t, cliValidUsername("Bad Name"))
	require.True(t, cliValidUsername("web_1"))
	_, err := resellerUser(context.Background(), "Bad Name")
	require.ErrorContains(t, err, "invalid")
	pkg, err := resolveResellerPackage(context.Background(), resellerPackageLookup{}, "basic")
	require.NoError(t, err)
	require.Equal(t, "package-id", pkg.ID)
	_, err = resolveResellerPackage(context.Background(), resellerPackageLookup{}, "missing")
	require.ErrorContains(t, err, "unknown package")
}
