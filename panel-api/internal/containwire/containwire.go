// Package containwire builds the one containops.Deps the panel and the CLI
// share, so no entry point can run Contain or Release with an effect left
// unwired. Build fails closed: a missing input is an error, never a Deps
// with a hole in it.
package containwire

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/cronops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dockerapp"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/workerops"
)

// Inputs is everything Build needs. Every field is required except SSOKey.
type Inputs struct {
	Containments   repository.AccountContainmentRepository
	EgressPolicies containops.EgressPolicyRepo
	Users          repository.UserRepository
	Domains        repository.DomainRepository
	PythonApps     repository.PythonAppRepository
	DockerApps     repository.DockerAppRepository
	CronJobs       repository.CronJobRepository
	Workers        repository.BackgroundWorkerRepository
	Packages       cronops.PackageFinder
	// SSOKey seals worker env; nil means no key is configured. The ONLY Inputs
	// field that may be nil.
	SSOKey  *ssokey.Key
	Agent   agent.AgentInterface
	Catalog *dockerapp.Catalog
	// Apply converges the egress, resolver and mail holds from the database.
	Apply func(ctx context.Context) []string
	Log   *slog.Logger
}

// isNil reports a nil value of any nilable kind, including an interface that
// holds a typed nil pointer (the trap a nil *agent.Client sets).
func isNil(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Interface:
		return v.IsNil() || isNil(v.Elem())
	case reflect.Ptr, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// unset names the nil fields of a struct, in field order.
func unset(s any) []string {
	v := reflect.ValueOf(s)
	var names []string
	for i := 0; i < v.NumField(); i++ {
		if isNil(v.Field(i)) {
			names = append(names, v.Type().Field(i).Name)
		}
	}
	return names
}

// UnsetFields names the fields of d that are nil. Build leaves none; tests
// of any other Deps constructor use it to prove the same.
func UnsetFields(d containops.Deps) []string { return unset(d) }

// Build returns a fully wired Deps, or an error naming the first nil input.
func Build(in Inputs) (containops.Deps, error) {
	for _, name := range unset(in) {
		if name == "SSOKey" { // the one optional input: no key configured is a valid state
			continue
		}
		return containops.Deps{}, fmt.Errorf("containwire: input %s is nil", name)
	}

	siteOffline, siteOnline := containops.NewSiteEffects(containops.SiteEffects{
		Domains: in.Domains,
		Apps:    in.PythonApps,
		Agent:   in.Agent,
		Users:   in.Users,
	})
	// The cron hold calls the agent and reads the account's jobs; without
	// Agent and CronJobs the hold is a no-op that only warns.
	susp := suspendops.Deps{
		Agent:         in.Agent,
		CronJobs:      in.CronJobs,
		Apps:          in.PythonApps,
		Log:           in.Log,
		CronContained: containops.CronHeldFunc(in.Containments),
	}

	wd := workerops.Deps{Users: in.Users, Packages: in.Packages, Workers: in.Workers, SSOKey: in.SSOKey, Agent: in.Agent, Containments: in.Containments}

	d := containops.Deps{
		Containments:   in.Containments,
		EgressPolicies: in.EgressPolicies,
		Users:          in.Users,
		Log:            in.Log,
		Apply:          in.Apply,
		SiteOffline:    siteOffline,
		SiteOnline:     siteOnline,
		HoldCron: func(ctx context.Context, userID, username string) []string {
			return suspendops.HoldCron(ctx, susp, userID, username)
		},
		ReleaseRootCron: func(ctx context.Context, userID string) []string {
			return suspendops.ReleaseRootCron(ctx, susp, userID)
		},
		HoldWorkers:    workerops.HoldFunc(wd),
		ReleaseWorkers: workerops.ReleaseFunc(wd),
		DockerStop:     containops.NewDockerStop(in.DockerApps, in.Agent, in.Log),
		DockerStart: containops.NewDockerStart(in.DockerApps, in.Containments, in.Agent,
			api.TenantValidateGate(in.Catalog, in.Users), containops.OwnerSuspended(in.Users), in.Log),
	}
	if missing := UnsetFields(d); len(missing) > 0 {
		return containops.Deps{}, fmt.Errorf("containwire: Deps field %s left unset", missing[0])
	}
	return d, nil
}
