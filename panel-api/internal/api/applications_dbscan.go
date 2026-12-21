package api

// applications_dbscan.go: the WordPress database scan (contract in
// agentwire/wp_db_scan.go). Read-only; the findings are heuristic.

import (
	"context"
	"encoding/json"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// RunWordPressDBScan scans one install's database now and waits for the
// findings: the CLI path (jabali app db-scan). Nothing is stored or changed.
//
// The database name comes from the panel record (wpDBInstallFor).
func RunWordPressDBScan(ctx context.Context, cfg ApplicationHandlerConfig, installID string) (*agentwire.WPDBScanResult, error) {
	t, err := wpDBInstallFor(ctx, cfg, installID)
	if err != nil {
		return nil, err
	}
	raw, err := cfg.Agent.Call(ctx, agentwire.WPDBScanCmd, agentwire.WPDBScanParams{
		OSUser: t.osUser, DBName: t.db.Name, InstallPath: t.installPath, Domain: t.dom.Name, AlsoWWW: t.inst.UseWWW,
	})
	if err != nil {
		return nil, fmt.Errorf("scan the database: %w", err)
	}
	var res agentwire.WPDBScanResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("read the scan result: %w", err)
	}
	return &res, nil
}
