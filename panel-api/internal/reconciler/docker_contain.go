package reconciler

import (
	"context"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// dockerContainedOwners returns the owners whose containment record has Docker
// set. ok is false when the list could not be read: the caller then dispatches
// no install or update for any tenant app this pass and keeps the previous
// state (C2b-4). With no containment repo wired the set is empty and ok.
func (r *Reconciler) dockerContainedOwners(ctx context.Context) (owners map[string]bool, ok bool) {
	owners = map[string]bool{}
	if r.accountContainments == nil {
		return owners, true
	}
	rows, err := r.accountContainments.ListAll(ctx)
	if err != nil {
		r.log.Warn("dockerapp: containment list failed; no tenant install/update this pass", "err", err)
		return nil, false
	}
	for _, row := range rows {
		if row.Docker {
			owners[row.UserID] = true
		}
	}
	return owners, true
}

// containDockerApp stops a contained(docker) owner's app that is still up and
// marks it contain_stopped. It never installs or updates it, and an app that
// is already stopped (or never installed) is left exactly as it is.
// Per pass only live statuses are stopped: stopping every stopped/failed app on
// every pass is too heavy; Contain (containops.NewDockerStop) stops them once.
func (r *Reconciler) containDockerApp(ctx context.Context, a *models.DockerApp) {
	if !containops.NeedsContainStop(a.Status) {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := r.agent.Call(callCtx, "docker_app.stop", map[string]any{"slug": a.EffectiveSlug()}); err != nil {
		r.log.Warn("dockerapp: containment stop failed", "id", a.ID, "slug", a.Slug, "err", err)
		return
	}
	if err := r.dockerApps.SetContainStopped(ctx, a.ID, true); err != nil {
		r.log.Warn("dockerapp: containment marker failed", "id", a.ID, "err", err)
	}
	if err := r.dockerApps.UpdateStatus(ctx, a.ID, models.DockerAppStatusStopped, nil); err != nil {
		r.log.Warn("dockerapp: containment status update failed", "id", a.ID, "err", err)
	}
	r.log.Info("dockerapp: stopped app of a contained account", "id", a.ID, "slug", a.Slug)
}
