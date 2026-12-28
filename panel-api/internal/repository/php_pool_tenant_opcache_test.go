package repository

import (
	"os"
	"strings"
	"testing"
)

// GH #2964: deleting a pool removes the tenant's OPcache rows with it; the
// foreign key does it, so the migration must keep the cascade and the collation
// of the table it points at.
func TestTenantOpcacheMigration_CascadesWithThePool(t *testing.T) {
	raw, err := os.ReadFile("../db/migrations/000382_php_pool_tenant_opcache.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(raw)
	for _, want := range []string{
		"REFERENCES php_pools(id) ON DELETE CASCADE",
		"UNIQUE KEY uniq_tenant_opcache_pool_directive (pool_id, directive)",
		"COLLATE=utf8mb4_unicode_ci",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("migration lacks %q", want)
		}
	}
}
