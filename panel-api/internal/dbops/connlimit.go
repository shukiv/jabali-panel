package dbops

import (
	"context"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbconnlimit"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// CreateConnectionLimit returns the connection limit a database user the
// panel creates for userID carries from its first moment: the owner's MariaDB
// limit, or the PostgreSQL per-user setting. 0 means send none: a repository
// is not wired, or a read failed, and the connection-limit converger puts the
// account on its limit within a pass. The create is never failed over it.
func CreateConnectionLimit(ctx context.Context, limits repository.DBConnLimitRepository, settings repository.ServerSettingsRepository, userID, engine string) int {
	if engine == "postgres" {
		if settings == nil {
			return 0
		}
		s, err := settings.Get(ctx)
		if err != nil || s == nil {
			return 0
		}
		n, _ := dbconnlimit.Postgres(s.PostgresMaxConnectionsPerUser)
		return n
	}
	if limits == nil {
		return 0
	}
	a, err := limits.AccountFor(ctx, userID)
	if err != nil {
		return 0
	}
	if a == nil {
		// An owner with no username (an admin) has no PHP workers.
		return dbconnlimit.MariaDB(false, 0, 0)
	}
	return dbconnlimit.MariaDB(a.HasPackage, a.PackageCap, a.PoolSum)
}
