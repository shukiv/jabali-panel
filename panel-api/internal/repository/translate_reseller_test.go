package repository

import (
	"errors"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestTranslateResellerTriggersRequiresExactSQLStateAndMessage(t *testing.T) {
	tests := []struct {
		name, msg string
		state     [5]byte
		plain     bool
		want      error
	}{
		{"owner mismatch exact", "package owner does not match user parent", [5]byte{'4', '5', '0', '0', '0'}, false, ErrPackageOwnerMismatch},
		{"immutable exact", "reseller package ownership is immutable", [5]byte{'4', '5', '0', '0', '0'}, false, ErrResellerPackageImmutable},
		{"base exact", "reseller package base must be an admin package", [5]byte{'4', '5', '0', '0', '0'}, false, ErrBaseNotAdminPackage},
		{"same text wrong state", "package owner does not match user parent", [5]byte{'2', '3', '0', '0', '0'}, false, nil},
		{"same text plain error", "package owner does not match user parent", [5]byte{}, true, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.plain {
				err = errors.New(tc.msg)
			} else {
				err = &mysql.MySQLError{Number: 1644, SQLState: tc.state, Message: tc.msg}
			}
			got := translate(err)
			if tc.want == nil {
				if errors.Is(got, ErrPackageOwnerMismatch) || errors.Is(got, ErrResellerPackageImmutable) || errors.Is(got, ErrBaseNotAdminPackage) {
					t.Fatalf("unexpected typed mapping: %v", got)
				}
				return
			}
			if !errors.Is(got, tc.want) {
				t.Fatalf("translate = %v, want %v", got, tc.want)
			}
		})
	}
}
