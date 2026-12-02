package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type itflowHardenInstalls interface {
	ListReadyIDsByAppType(ctx context.Context, appType string) ([]string, error)
	FindByID(ctx context.Context, id string) (*models.ApplicationInstall, error)
}

type itflowHardenDomains interface {
	FindByID(ctx context.Context, id string) (*models.Domain, error)
}

type itflowHardenAgent interface {
	Call(ctx context.Context, command string, params any) (json.RawMessage, error)
}

// hardenITFlowInstalls gives every ready ITFlow install its nginx deny
// include (agent itflow.nginx_harden): the paths ITFlow's .htaccess files
// keep from the web, which nginx does not read. A new install gets it from
// the installer; installs made before that get it at the first start of a
// panel that has this, and later starts find it in place and change nothing.
// It returns how many installs changed, and every install it could not do.
func hardenITFlowInstalls(ctx context.Context, ag itflowHardenAgent, installs itflowHardenInstalls, domains itflowHardenDomains) (int, error) {
	ids, err := installs.ListReadyIDsByAppType(ctx, "itflow")
	if err != nil {
		return 0, fmt.Errorf("list ITFlow installs: %w", err)
	}
	changed := 0
	var errs []error
	for _, id := range ids {
		inst, err := installs.FindByID(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("install %s: %w", id, err))
			continue
		}
		dom, err := domains.FindByID(ctx, inst.DomainID)
		if err != nil {
			errs = append(errs, fmt.Errorf("install %s: domain %s: %w", id, inst.DomainID, err))
			continue
		}
		raw, err := ag.Call(ctx, "itflow.nginx_harden", map[string]any{
			"domain":       dom.Name,
			"subdirectory": inst.Subdirectory,
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("install %s on %s: %w", id, dom.Name, err))
			continue
		}
		var out struct {
			Changed bool `json:"changed"`
		}
		if json.Unmarshal(raw, &out) == nil && out.Changed {
			changed++
		}
	}
	return changed, errors.Join(errs...)
}
