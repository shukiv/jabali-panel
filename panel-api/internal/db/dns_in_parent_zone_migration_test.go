package db

import (
	"io/fs"
	"strings"
	"testing"
)

// GH #2846: the migration text itself. The integration test applies it to a
// database; this one runs everywhere and pins what the spec fixes: the three
// columns, their defaults, and the data update LAST.
func TestDNSInParentZoneMigration_Shape(t *testing.T) {
	root, err := migrationsFSRoot()
	if err != nil {
		t.Fatal(err)
	}
	// The number is not pinned: the file is renumbered when it merges.
	ups, err := fs.Glob(root, "*_dns_subdomain_in_parent_zone.up.sql")
	if err != nil || len(ups) != 1 {
		t.Fatalf("up file: %v %v", ups, err)
	}
	up, err := fs.ReadFile(root, ups[0])
	if err != nil {
		t.Fatalf("up file: %v", err)
	}
	down, err := fs.ReadFile(root, strings.TrimSuffix(ups[0], ".up.sql")+".down.sql")
	if err != nil {
		t.Fatalf("down file: %v", err)
	}
	sql := string(up)
	for _, want := range []string{
		"ADD COLUMN dns_subdomain_in_parent_zone TINYINT(1) NOT NULL DEFAULT 0",
		"ADD COLUMN dns_in_parent_zone TINYINT(1) NULL DEFAULT NULL",
		"ADD COLUMN published_in_zone_id CHAR(26) NULL DEFAULT NULL",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("up migration lacks %q", want)
		}
	}
	update := strings.Index(sql, "UPDATE domains SET dns_in_parent_zone = 0;")
	if update < 0 {
		t.Fatal("up migration does not set existing domains to No")
	}
	if i := strings.LastIndex(sql, "ALTER TABLE"); i > update {
		t.Error("the data update must come after every schema change")
	}
	if strings.Contains(sql[update+1:], "UPDATE domains SET dns_in_parent_zone = 0;") {
		t.Error("the update appears twice")
	}
	for _, col := range []string{"published_in_zone_id", "dns_in_parent_zone", "dns_subdomain_in_parent_zone"} {
		if !strings.Contains(string(down), "DROP COLUMN "+col) {
			t.Errorf("down migration does not drop %s", col)
		}
	}
}
