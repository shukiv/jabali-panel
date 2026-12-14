package authztest

import (
	"reflect"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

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
