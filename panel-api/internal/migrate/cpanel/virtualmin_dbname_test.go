package cpanel

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVirtualminDBNames(t *testing.T) {
	cases := []struct{ file, final, base string }{{"vmin_shop.sql", "shop_shop", "vmin_shop"}, {"vmin_my_store.sql", "shop_my_store", "vmin_my_store"}, {"vmin_acme_app.sql", "shop_acme_app", "vmin_acme_app"}}
	for _, tc := range cases {
		final, base, ok := deriveDestDBName(tc.file, "shop")
		if !ok || final != tc.final || base != tc.base {
			t.Errorf("deriveDestDBName(%q) = %q, %q, %v", tc.file, final, base, ok)
		}
	}
	path := filepath.Join(t.TempDir(), "mysql.sql")
	content := "GRANT USAGE ON *.* TO 'shop'@'localhost' IDENTIFIED BY PASSWORD '*0123456789ABCDEF0123456789ABCDEF01234567';\n"
	for _, tc := range cases {
		content += "GRANT ALL PRIVILEGES ON `" + tc.base + "`.* TO 'shop'@'localhost';\n"
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal("write grants")
	}
	users, err := ParseMySQLGrants(path)
	if err != nil {
		t.Fatal("parse grants")
	}
	if len(users) != 1 || users[0].Name != "shop" {
		t.Fatalf("unexpected grants result")
	}
	want := map[string]bool{}
	for _, tc := range cases {
		want[tc.base] = true
	}
	if len(users[0].Grant) != len(want) {
		t.Fatalf("unexpected grant count")
	}
	for _, g := range users[0].Grant {
		if !want[g.SourceDB] {
			t.Errorf("unexpected source database %q", g.SourceDB)
		}
	}
}
