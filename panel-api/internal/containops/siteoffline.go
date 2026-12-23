package containops

import (
	"context"
	"encoding/json"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// The vhost itself needs no step here: like a suspension, the effect is the
// is_enabled column, and the reconciler converges nginx from it.

// SiteDomains is the slice of repository.DomainRepository the site_offline
// effect needs.
type SiteDomains interface {
	ContainDisableByUserID(ctx context.Context, userID string) (int64, error)
	ContainReleaseByUserID(ctx context.Context, userID string) (int64, error)
}

// SiteApps is the slice of repository.PythonAppRepository it needs.
type SiteApps interface {
	ListByUser(ctx context.Context, userID string) ([]*models.PythonApp, error)
	UpdateStatus(ctx context.Context, id, status string, lastError *string) error
	SetSuspendStopped(ctx context.Context, id string, stopped bool) error
	SetContainStopped(ctx context.Context, id string, stopped bool) error
}

// SiteAgent is the slice of the agent client it needs.
type SiteAgent interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// SiteEffects runs the site_offline effect for domains and Python/Node apps.
type SiteEffects struct {
	Domains SiteDomains
	Apps    SiteApps
	Agent   SiteAgent
	Users   UsersRepo
}

// NewSiteEffects returns the SiteOffline and SiteOnline funcs of Deps. A nil
// dependency makes its step a warning, never a silent skip.
func NewSiteEffects(s SiteEffects) (offline, online func(ctx context.Context, userID string) []string) {
	return s.Offline, s.Online
}

func siteOffline(ctx context.Context, d Deps, e Effects, userID string) []string {
	if !e.SiteOffline {
		return nil
	}
	if d.SiteOffline == nil {
		return []string{"site_offline_skipped: not wired"}
	}
	return d.SiteOffline(ctx, userID)
}

func siteOnline(ctx context.Context, d Deps, e *Effects, userID string) []string {
	if e != nil && !e.SiteOffline {
		return nil
	}
	if d.SiteOnline == nil {
		return []string{"site_online_skipped: not wired"}
	}
	return d.SiteOnline(ctx, userID)
}

// Offline disables the user's domains and stops its apps, recording the apps
// that were running (or that a suspension had stopped) so Online starts them.
func (s SiteEffects) Offline(ctx context.Context, userID string) []string {
	return s.hold(ctx, userID, false)
}

// Hold re-applies Offline on a reconciler pass: domains are disabled again
// (idempotent) and only apps not yet stopped are stopped, so an app started
// since the containment, or one whose stop failed, goes down again.
func (s SiteEffects) Hold(ctx context.Context, userID string) []string {
	return s.hold(ctx, userID, true)
}

func (s SiteEffects) hold(ctx context.Context, userID string, skipStopped bool) []string {
	var warns []string
	if s.Domains == nil {
		warns = append(warns, "site_domains_skipped: not wired")
	} else if _, err := s.Domains.ContainDisableByUserID(ctx, userID); err != nil {
		warns = append(warns, "site_domains_failed: "+err.Error())
	}
	if s.Apps == nil || s.Agent == nil {
		return append(warns, "site_apps_skipped: not wired")
	}
	apps, err := s.Apps.ListByUser(ctx, userID)
	if err != nil {
		return append(warns, "site_apps_failed: "+err.Error())
	}
	for _, app := range apps {
		if skipStopped && app.Status == models.PythonAppStatusStopped {
			continue
		}
		raw, err := s.Agent.Call(ctx, "app.suspend", map[string]any{"app_id": app.ID})
		if err != nil {
			warns = append(warns, fmt.Sprintf("site_app_stop_failed(%s): %v", app.ID, err))
			continue
		}
		var res struct {
			WasActive bool `json:"was_active"`
		}
		if uErr := json.Unmarshal(raw, &res); uErr != nil {
			// Unknown state: assume it ran, so release starts it again.
			warns = append(warns, fmt.Sprintf("site_app_reply_unreadable(%s): %v", app.ID, uErr))
			res.WasActive = true
		}
		if res.WasActive || app.SuspendStopped {
			if err := s.Apps.SetContainStopped(ctx, app.ID, true); err != nil {
				warns = append(warns, fmt.Sprintf("site_app_record_failed(%s): %v", app.ID, err))
			}
		}
		if app.Status != models.PythonAppStatusStopped {
			if err := s.Apps.UpdateStatus(ctx, app.ID, models.PythonAppStatusStopped, nil); err != nil {
				warns = append(warns, fmt.Sprintf("site_app_status_failed(%s): %v", app.ID, err))
			}
		}
	}
	return warns
}

// Online re-enables the domains and starts the apps no other hold keeps off,
// then clears the containment's markers.
func (s SiteEffects) Online(ctx context.Context, userID string) []string {
	var warns []string
	if s.Domains == nil {
		warns = append(warns, "site_domains_skipped: not wired")
	} else if _, err := s.Domains.ContainReleaseByUserID(ctx, userID); err != nil {
		warns = append(warns, "site_domains_failed: "+err.Error())
	}
	if s.Apps == nil || s.Agent == nil {
		return append(warns, "site_apps_skipped: not wired")
	}
	apps, err := s.Apps.ListByUser(ctx, userID)
	if err != nil {
		return append(warns, "site_apps_failed: "+err.Error())
	}
	suspended := true // unknown counts as suspended: start nothing
	if s.Users != nil {
		if u, err := s.Users.FindByID(ctx, userID); err == nil && u != nil {
			suspended = u.Suspended
		}
	}
	for _, app := range apps {
		if !app.ContainStopped {
			continue
		}
		if suspended && !app.SuspendStopped {
			// The suspension's hold has not seen this app yet: it owns it now.
			if err := s.Apps.SetSuspendStopped(ctx, app.ID, true); err != nil {
				warns = append(warns, fmt.Sprintf("site_app_record_failed(%s): %v", app.ID, err))
			}
		} else if !app.SuspendStopped {
			if _, err := s.Agent.Call(ctx, "app.resume", map[string]any{"app_id": app.ID}); err != nil {
				warns = append(warns, fmt.Sprintf("site_app_start_failed(%s): %v", app.ID, err))
			}
		}
		if err := s.Apps.SetContainStopped(ctx, app.ID, false); err != nil {
			warns = append(warns, fmt.Sprintf("site_app_record_failed(%s): %v", app.ID, err))
		}
	}
	return warns
}
