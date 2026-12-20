package reconciler

import (
	"context"
	"sort"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
)

// A zero interval would audit on every tick. This projection applies only
// changes; the process-local ledger starts empty on each boot.
var PhaseAppSecOperator = Phase{Name: "crowdsec.appsec_operator", AuditInterval: time.Duration(1<<63 - 1)}

var appSecOperatorNow = time.Now

func (r *Reconciler) WithAppSecOperator(deps appsecops.Deps) *Reconciler {
	r.appsecOperator = &deps
	return r
}

// reconcileAppSecOperator retries failed lifecycle fast paths and observes
// changes from other processes (including CLI host-mode edits).
func (r *Reconciler) reconcileAppSecOperator(ctx context.Context) {
	if r.appsecOperator == nil {
		return
	}
	d := *r.appsecOperator
	fail := func(err error) {
		r.log.Warn("appsec: operator WAF projection failed; will retry next tick", "err", err)
	}
	rows, err := d.Exclusions.List(ctx)
	if err != nil {
		fail(err)
		return
	}
	modes, err := d.HostModes.List(ctx)
	if err != nil {
		fail(err)
		return
	}
	exclusions := make([]appseccfg.Exclusion, 0, len(rows))
	for _, row := range rows {
		exclusions = append(exclusions, appsecops.ExclusionOf(row))
	}
	exclusions = appseccfg.ActiveExclusions(exclusions, appSecOperatorNow())
	// Exclusion notes and request conditions render too. IDs and timestamps do not.
	p := appseccfg.NewOperatorApplyParams(exclusions, nil)
	sort.Slice(p.Exclusions, func(i, j int) bool { return fingerprint(p.Exclusions[i]) < fingerprint(p.Exclusions[j]) })
	sort.Slice(p.LoginGatedExclusions, func(i, j int) bool {
		return fingerprint(p.LoginGatedExclusions[i]) < fingerprint(p.LoginGatedExclusions[j])
	})
	sort.Slice(p.ConditionedExclusions, func(i, j int) bool {
		return fingerprint(p.ConditionedExclusions[i]) < fingerprint(p.ConditionedExclusions[j])
	})
	type hostMode struct{ Host, Mode string }
	hosts := make([]hostMode, 0, len(modes))
	for _, mode := range modes {
		hosts = append(hosts, hostMode{strings.ToLower(mode.Host), mode.Mode})
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Host < hosts[j].Host })
	hash := fingerprint(struct {
		Exclusions            []appseccfg.Exclusion
		LoginGatedExclusions  []appseccfg.Exclusion
		ConditionedExclusions []appseccfg.ConditionedExclusion
		Hosts                 []hostMode
	}{p.Exclusions, p.LoginGatedExclusions, p.ConditionedExclusions, hosts})
	_, err = r.project(ctx, PhaseAppSecOperator, "operator", hash, false, func() error {
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		_, err := appsecops.Apply(cctx, d)
		return err
	})
	if err != nil {
		fail(err)
	}
}
