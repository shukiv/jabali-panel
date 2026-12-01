package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// GH #2638: an imported database keeps its source name, hyphens included, and
// restore accepts it, so a backup must take it too. A name that could read as
// a mariadb-dump option, or carries quoting or path characters, stays refused.
func TestBackupDatabases_DBNames(t *testing.T) {
	// No restic on PATH: a name that passes validation stops at "restic
	// missing", before any command runs.
	t.Setenv("PATH", t.TempDir())
	ulid := "01" + strings.Repeat("A", 24)
	refused := func(db string) (bool, error) {
		raw, _ := json.Marshal(map[string]any{
			"job_id": ulid, "user_id": ulid, "username": "engelhartvpw", "databases": []string{db},
		})
		_, err := backupDatabasesHandler(context.Background(), raw)
		return err != nil && strings.Contains(err.Error(), "database name invalid"), err
	}

	for _, db := range []string{"engelhart-vpw", "site_db", "A", "db_123-x"} {
		if bad, err := refused(db); bad {
			t.Errorf("%q refused: %v", db, err)
		}
	}
	for _, db := range []string{"", "-x", "--defaults-extra-file=/tmp/x", "1db", "db name", "db`x`", "db';--", "../etc", "a.b"} {
		if bad, err := refused(db); !bad {
			t.Errorf("%q not refused (err: %v)", db, err)
		}
	}
}
