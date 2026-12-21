package api

// applications_dbscan.go: the WordPress database scan (contract in
// agentwire/wp_db_scan.go). Read-only; the findings are heuristic.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// RunWordPressDBScan scans one install's database now and waits for the
// findings: the CLI path (jabali app db-scan). Nothing is stored or changed.
//
// The database name comes from the panel record: the install's database row,
// which must belong to the install's owner.
func RunWordPressDBScan(ctx context.Context, cfg ApplicationHandlerConfig, installID string) (*agentwire.WPDBScanResult, error) {
	if cfg.Agent == nil {
		return nil, errors.New("the agent is not configured")
	}
	inst, err := cfg.ApplicationInstalls.FindByID(ctx, installID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("install %s not found", installID)
	}
	if inst.AppType != "wordpress" {
		return nil, fmt.Errorf("install %s is %s, not WordPress", installID, inst.AppType)
	}
	installPath, osUser, missing := wpInstallTarget(ctx, cfg, inst)
	if missing != "" {
		return nil, fmt.Errorf("install %s: %s", installID, missing)
	}
	dom, err := cfg.Domains.FindByID(ctx, inst.DomainID)
	if err != nil || dom == nil {
		return nil, fmt.Errorf("install %s: domain_not_found", installID)
	}
	if inst.DBIDOr() == "" {
		return nil, fmt.Errorf("install %s has no database on record", installID)
	}
	db, err := cfg.Databases.FindByID(ctx, inst.DBIDOr())
	if err != nil || db == nil {
		return nil, fmt.Errorf("install %s: its database record was not found", installID)
	}
	if db.UserID != inst.UserID {
		return nil, fmt.Errorf("install %s: its database record belongs to another account; not scanned", installID)
	}
	if db.Engine != "mariadb" {
		return nil, fmt.Errorf("install %s: its database is %s, not MariaDB", installID, db.Engine)
	}
	raw, err := cfg.Agent.Call(ctx, agentwire.WPDBScanCmd, agentwire.WPDBScanParams{
		OSUser: osUser, DBName: db.Name, InstallPath: installPath, Domain: dom.Name, AlsoWWW: inst.UseWWW,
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
