package appsecops

import (
	"context"
	"fmt"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type DomainDetectStore interface {
	SetWafDetect(ctx context.Context, id string, on bool) error
}

var ErrHostModeLimit = fmt.Errorf("the limit of %d WAF host modes would be exceeded", appseccfg.MaxHostModes)

// SyncHost drops stale host modes after a lifecycle change. An unknown local
// snapshot always applies: another process may have rendered the old name.
func SyncHost(ctx context.Context, d Deps, name string) error {
	mu.Lock()
	defer mu.Unlock()
	name = strings.ToLower(name)
	_, apex := lastRenderedHosts[name]
	_, www := lastRenderedHosts["www."+name]
	if lastRenderedHosts == nil || apex || www {
		_, err := applyLocked(ctx, d)
		return err
	}
	return nil
}

// SetDomainDetect changes only the admin-owned flag and keeps its rendered
// state in step, undoing the write if the agent cannot apply it.
func SetDomainDetect(ctx context.Context, d Deps, store DomainDetectStore, dom *models.Domain, on bool) (appseccfg.OperatorApplyResult, error) {
	mu.Lock()
	defer mu.Unlock()
	if store == nil || dom == nil || d.Agent == nil || d.HostModes == nil || d.Exclusions == nil {
		return appseccfg.OperatorApplyResult{}, ErrNotConfigured
	}
	old := dom.WafDetect
	if on == old {
		return applyDetached(ctx, d)
	}
	if on {
		modes, err := d.HostModes.List(ctx)
		if err != nil {
			return appseccfg.OperatorApplyResult{}, fmt.Errorf("list effective host modes: %w", err)
		}
		hosts := make(map[string]struct{}, len(modes)+2)
		for _, mode := range modes {
			hosts[strings.ToLower(mode.Host)] = struct{}{}
		}
		name := strings.ToLower(dom.Name)
		hosts[name], hosts["www."+name] = struct{}{}, struct{}{}
		if len(hosts) > appseccfg.MaxHostModes {
			return appseccfg.OperatorApplyResult{}, ErrHostModeLimit
		}
	}
	if err := store.SetWafDetect(ctx, dom.ID, on); err != nil {
		return appseccfg.OperatorApplyResult{}, fmt.Errorf("save domain WAF detection-only: %w", err)
	}
	res, err := applyDetached(ctx, d)
	if err != nil {
		return appseccfg.OperatorApplyResult{}, undo(ctx, d, err, func(c context.Context) error {
			return store.SetWafDetect(c, dom.ID, old)
		})
	}
	dom.WafDetect = on
	return res, nil
}

// HostSync adapts the shared operation to lifecycle hooks. Nil skips unwired
// profiles; the normal panel wires all three dependencies.
func HostSync(d Deps) func(context.Context, string) error {
	if d.Agent == nil || d.Exclusions == nil || d.HostModes == nil {
		return nil
	}
	return func(ctx context.Context, name string) error { return SyncHost(ctx, d, name) }
}
