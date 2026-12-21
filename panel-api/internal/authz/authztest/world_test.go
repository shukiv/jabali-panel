package authztest

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// The reseller package ids are real ULIDs (the routes answer 404 for anything
// else before a lookup) and are neither tenant B's nor "missing" ids.
func TestResellerPackageFixtures(t *testing.T) {
	for _, id := range []string{ResellerPackage1, ResellerPackage2} {
		if !ids.IsValidULID(id) || strings.HasPrefix(id, BPrefix) || strings.HasPrefix(id, MissingPrefix) {
			t.Errorf("%s is not a usable fixture id", id)
		}
	}
	var store repository.ResellerPackageStore = resellerPackageHarnessStore{}
	ctx := context.Background()
	if p, err := store.GetOwned(ctx, Reseller1, ResellerPackage1); err != nil || p.Package.ID != ResellerPackage1 {
		t.Errorf("own package: %v, %v", p, err)
	}
	_, foreign := store.GetOwned(ctx, Reseller1, ResellerPackage2)
	_, missing := store.GetOwned(ctx, Reseller1, MissingPrefix+"0000000000000000000001")
	if !errors.Is(foreign, repository.ErrNotFound) || foreign != missing {
		t.Errorf("another reseller's package gives %v, a missing id %v; want the same ErrNotFound", foreign, missing)
	}
	if _, err := store.DeleteOwned(ctx, Reseller2, ResellerPackage1); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("delete of another reseller's package: %v", err)
	}
	if _, _, err := store.UpdateOwned(ctx, Reseller2, ResellerPackage1, nil, nil); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("update of another reseller's package: %v", err)
	}
	if list, err := store.ListOwned(ctx, Reseller2); err != nil || len(list) != 1 || list[0].Package.ID != ResellerPackage2 {
		t.Errorf("list: %v, %v", list, err)
	}
}

func TestResellerCustomerFixturesUseParentUserID(t *testing.T) {
	for _, tc := range []struct {
		reseller, customer string
	}{
		{Reseller1, Customer1},
		{Reseller2, Customer2},
	} {
		var customer models.User
		(&World{}).fillStruct(reflect.ValueOf(&customer).Elem(), tc.customer, tc.customer)
		if customer.ParentUserID == nil || *customer.ParentUserID != tc.reseller {
			t.Errorf("customer %s parent = %v, want %s", tc.customer, customer.ParentUserID, tc.reseller)
		}
	}
}
