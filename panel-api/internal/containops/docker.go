package containops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// DockerGuard returns ErrAccountContained (refuse.go) when a Docker app of a
// contained(docker) owner is asked to install, start, restart or update. The
// API maps it to HTTP 409 account_contained; the CLI prints AccountContainedDetail.

// AccountContainedDetail is the human text of the refusal.
const AccountContainedDetail = "the account is contained: its Docker apps stay stopped until the containment is released"

// ContainmentGetter is the slice of AccountContainmentRepository the guard needs.
type ContainmentGetter interface {
	Get(ctx context.Context, userID string) (*models.AccountContainment, error)
}

// DockerGuard refuses a bring-up of a Docker app owned by userID while the
// owner has a containment record with Docker set. It keys on the RECORD, not on
// the per-app marker, so an app created or stopped before the containment is
// refused too. A nil/empty owner (admin app) and a nil repo (unwired test
// fixture) pass; any read error other than "not found" refuses with
// ErrContainmentUnreadable (fail safe, never ErrAccountContained).
func DockerGuard(ctx context.Context, repo ContainmentGetter, userID *string) error {
	if repo == nil || userID == nil || *userID == "" {
		return nil
	}
	row, err := repo.Get(ctx, *userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("%w: %v", ErrContainmentUnreadable, err)
	}
	if row != nil && row.Docker {
		return ErrAccountContained
	}
	return nil
}

// NeedsContainStop reports whether an app in this status has (or may have) a
// running stack that containment must stop. stopped, failed and deleted have
// none; pending has not been installed yet.
func NeedsContainStop(status string) bool {
	switch status {
	case models.DockerAppStatusRunning, models.DockerAppStatusInstalling,
		models.DockerAppStatusUpdating, models.DockerAppStatusRollingBack:
		return true
	}
	return false
}

// NewDockerStop builds Deps.DockerStop. It sends docker_app.stop for every app
// of the owner except pending (never installed) and deleted: a stopped or failed
// row can still have its stack up (failed update, stale status). Only rows that
// were live (NeedsContainStop) get contain_stopped and status stopped, so a
// release never starts an app the user had stopped. For the other rows the stop
// is a safety net. Failures are returned as warnings, never abort.
func NewDockerStop(apps repository.DockerAppRepository, ag agent.AgentInterface, log *slog.Logger) func(ctx context.Context, userID string) []string {
	return func(ctx context.Context, userID string) []string {
		list, err := apps.ListByUserID(ctx, userID)
		if err != nil {
			return []string{"docker_list_failed: " + err.Error()}
		}
		var warnings []string
		for _, app := range list {
			if app.Status == models.DockerAppStatusPending || app.Status == models.DockerAppStatusDeleted {
				continue
			}
			live := NeedsContainStop(app.Status)
			actx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if _, err := ag.Call(actx, "docker_app.stop", map[string]any{"slug": app.EffectiveSlug()}); err != nil {
				if !live && isAgentNotFound(err) {
					// No compose.yml (e.g. a failed install): nothing is up.
					cancel()
					continue
				}
				warnings = append(warnings, "docker_stop_failed: "+app.EffectiveSlug()+": "+err.Error())
				logWarn(log, "containment: docker_app.stop failed", "slug", app.EffectiveSlug(), "err", err)
				cancel()
				continue
			}
			if !live {
				cancel()
				continue
			}
			if err := apps.SetContainStopped(actx, app.ID, true); err != nil {
				warnings = append(warnings, "docker_marker_failed: "+app.EffectiveSlug()+": "+err.Error())
			}
			if err := apps.UpdateStatus(actx, app.ID, models.DockerAppStatusStopped, nil); err != nil {
				warnings = append(warnings, "docker_status_failed: "+app.EffectiveSlug()+": "+err.Error())
			}
			cancel()
		}
		return warnings
	}
}

// TenantGate adds the agent-side tenant compose gate params to a bring-up of a
// tenant-owned app, failing closed when it cannot be resolved.
type TenantGate func(ctx context.Context, app *models.DockerApp, params map[string]any) error

// NewDockerStart builds Deps.DockerStart: start every app of the owner that
// carries contain_stopped (the same agent verb + tenant gate + status write the
// admin "start" uses), then clear the marker on all the owner's apps. Apps
// stopped before the containment carry no marker and are never started. When
// the owner is suspended nothing is started (suspension never restarts apps),
// but the markers are still cleared.
func NewDockerStart(apps repository.DockerAppRepository, containments ContainmentGetter, ag agent.AgentInterface, gate TenantGate, isSuspended func(ctx context.Context, userID string) (bool, error), log *slog.Logger) func(ctx context.Context, userID string) []string {
	return func(ctx context.Context, userID string) []string {
		list, err := apps.ListByUserID(ctx, userID)
		if err != nil {
			return []string{"docker_list_failed: " + err.Error()}
		}
		suspended, serr := isSuspended(ctx, userID)
		var warnings []string
		if serr != nil {
			// Unknown suspension state: start nothing (suspension never restarts).
			suspended = true
			warnings = append(warnings, "docker_suspend_check_failed: "+serr.Error())
		}
		for _, app := range list {
			if !app.ContainStopped {
				continue
			}
			if !suspended && app.Status == models.DockerAppStatusStopped {
				// A containment set again since the release must win: re-read
				// the record right before each start (the reconciler stops
				// anything that slips through on its next pass).
				if gerr := DockerGuard(ctx, containments, &userID); gerr != nil {
					warnings = append(warnings, "docker_start_refused: "+app.EffectiveSlug()+": "+gerr.Error())
					continue
				}
				if w := startOne(ctx, apps, ag, gate, app, log); w != "" {
					// A failed start keeps the marker so the operator can see
					// which apps containment stopped.
					warnings = append(warnings, w)
					continue
				}
			}
			if err := apps.SetContainStopped(ctx, app.ID, false); err != nil {
				warnings = append(warnings, "docker_marker_clear_failed: "+app.EffectiveSlug()+": "+err.Error())
			}
		}
		return warnings
	}
}

func startOne(ctx context.Context, apps repository.DockerAppRepository, ag agent.AgentInterface, gate TenantGate, app *models.DockerApp, log *slog.Logger) string {
	actx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	params := map[string]any{"slug": app.EffectiveSlug()}
	if gate != nil {
		if err := gate(actx, app, params); err != nil {
			return "docker_start_gate_failed: " + app.EffectiveSlug() + ": " + err.Error()
		}
	}
	if _, err := ag.Call(actx, "docker_app.start", params); err != nil {
		logWarn(log, "containment: docker_app.start failed", "slug", app.EffectiveSlug(), "err", err)
		return "docker_start_failed: " + app.EffectiveSlug() + ": " + err.Error()
	}
	cleared := ""
	if err := apps.UpdateStatus(actx, app.ID, models.DockerAppStatusRunning, &cleared); err != nil {
		return "docker_status_failed: " + app.EffectiveSlug() + ": " + err.Error()
	}
	return ""
}

func isAgentNotFound(err error) bool {
	var ae *agent.AgentError
	return errors.As(err, &ae) && ae.Code == agent.CodeNotFound
}

func logWarn(log *slog.Logger, msg string, args ...any) {
	if log != nil {
		log.Warn(msg, args...)
	}
}

// dockerStop runs Deps.DockerStop when the Docker effect is requested.
func dockerStop(ctx context.Context, d Deps, userID string) []string {
	if d.DockerStop == nil {
		return []string{"docker_stop_skipped: not wired"}
	}
	return d.DockerStop(ctx, userID)
}

// dockerRelease runs Deps.DockerStart when a release clears the Docker effect.
func dockerRelease(ctx context.Context, d Deps, userID string) []string {
	if d.DockerStart == nil {
		return []string{"docker_start_skipped: not wired"}
	}
	return d.DockerStart(ctx, userID)
}

// clearsDocker reports whether a release with these effects clears Docker.
func clearsDocker(e *Effects) bool { return e == nil || e.Docker }

// OwnerSuspended is the isSuspended reader for NewDockerStart.
func OwnerSuspended(users UsersRepo) func(ctx context.Context, userID string) (bool, error) {
	return func(ctx context.Context, userID string) (bool, error) {
		u, err := users.FindByID(ctx, userID)
		if err != nil {
			return false, err
		}
		return u != nil && u.Suspended, nil
	}
}
