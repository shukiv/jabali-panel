package repository

import (
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestPackageAllowedForAllowedListOwnAndForeign(t *testing.T) {
	for _, tc := range []struct {
		name           string
		allowed, owned int64
		want           bool
	}{
		{"allowed-list", 1, 0, true}, {"own-package", 0, 1, true}, {"foreign-package", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			mock.ExpectQuery(`SELECT VERSION\(\)`).WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
			db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: false}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			if err != nil {
				t.Fatal(err)
			}
			if tc.allowed > 0 {
				mock.ExpectQuery(`SELECT count\(\*\) FROM `+"`reseller_packages`"+` WHERE reseller_id = \? AND package_id = \?`).WithArgs("r", "p").WillReturnRows(sqlmock.NewRows([]string{"count(*)"}).AddRow(tc.allowed))
			} else {
				mock.ExpectQuery(`SELECT count\(\*\) FROM `+"`reseller_packages`"+` WHERE reseller_id = \? AND package_id = \?`).WithArgs("r", "p").WillReturnRows(sqlmock.NewRows([]string{"count(*)"}).AddRow(0))
				mock.ExpectQuery(`SELECT count\(\*\) FROM `+"`hosting_packages`"+` WHERE id = \? AND owner_reseller_id = \?`).WithArgs("p", "r").WillReturnRows(sqlmock.NewRows([]string{"count(*)"}).AddRow(tc.owned))
			}
			got, err := packageAllowedFor(db, "r", "p")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("allowed = %v, want %v", got, tc.want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
