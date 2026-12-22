package containops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/egressops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

var (
	ErrNoUser             = errors.New("containops: no user")
	ErrAdminUser          = errors.New("containops: admin accounts cannot be contained")
	ErrNoUsername         = errors.New("containops: user has no linux username")
	ErrNoLinuxUID         = errors.New("containops: user has no linux uid")
	ErrReservedAccount    = errors.New("containops: reserved account name cannot be contained")
	ErrNoReason           = errors.New("containops: reason is required")
	ErrReasonTooLong      = errors.New("containops: reason must be at most 500 characters")
	ErrNoEffectSet        = errors.New("containops: at least one containment effect must be set")
	ErrEffectNotSupported = errors.New("containops: effect not supported yet")
	ErrBadSource          = errors.New("containops: source must be \"manual\" or \"auto\"")
)

type Effects struct {
	Egress      bool
	Cron        bool
	Mail        bool
	SiteOffline bool
	Docker      bool
}

func (e Effects) any() bool {
	return e.Egress || e.Cron || e.Mail || e.SiteOffline || e.Docker
}

func (e Effects) hasUnsupported() string {
	if e.Cron {
		return "cron"
	}
	if e.SiteOffline {
		return "site_offline"
	}
	if e.Docker {
		return "docker"
	}
	return ""
}

type ContainRequest struct {
	Reason              string
	Effects             Effects
	ContainedBy         *string
	Source              string
	MalwareEventID      *string
	MalwareQuarantineID *string
}

type Result struct {
	Containment *models.AccountContainment
	Released    bool
	Warnings    []string
}

type UsersRepo interface {
	FindByID(ctx context.Context, id string) (*models.User, error)
}

// EgressPolicyRepo is the slice of UserEgressPolicyRepository containops needs.
type EgressPolicyRepo interface {
	EnsureDefault(ctx context.Context, userID, defaultState string) error
}

type Deps struct {
	Containments   repository.AccountContainmentRepository
	EgressPolicies EgressPolicyRepo
	Users          UsersRepo
	Log            *slog.Logger
	Apply          func(ctx context.Context) []string
}

func Contain(ctx context.Context, d Deps, user *models.User, req ContainRequest) (Result, error) {
	if user == nil {
		return Result{}, ErrNoUser
	}
	if user.IsAdmin {
		return Result{}, ErrAdminUser
	}
	if user.Username == nil || *user.Username == "" {
		return Result{}, ErrNoUsername
	}
	if user.LinuxUID == nil {
		return Result{}, ErrNoLinuxUID
	}
	if accountguard.IsReservedAccount(*user.Username) {
		return Result{}, ErrReservedAccount
	}
	if strings.TrimSpace(req.Reason) == "" {
		return Result{}, ErrNoReason
	}
	if utf8.RuneCountInString(req.Reason) > 500 {
		return Result{}, ErrReasonTooLong
	}
	if req.Source != "manual" && req.Source != "auto" {
		return Result{}, ErrBadSource
	}
	if !req.Effects.any() {
		return Result{}, ErrNoEffectSet
	}
	if unsup := req.Effects.hasUnsupported(); unsup != "" {
		return Result{}, fmt.Errorf("%w: %s", ErrEffectNotSupported, unsup)
	}

	now := time.Now().UTC()

	row, err := d.Containments.Get(ctx, user.ID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return Result{}, fmt.Errorf("get containment: %w", err)
	}

	if req.Effects.Egress && d.EgressPolicies != nil {
		state, _ := egressops.SeedState(egressops.DefaultModePath)
		if err := d.EgressPolicies.EnsureDefault(ctx, user.ID, state); err != nil {
			return Result{}, fmt.Errorf("ensure egress policy: %w", err)
		}
	}

	if row != nil {
		row.Egress = row.Egress || req.Effects.Egress
		row.Cron = row.Cron || req.Effects.Cron
		row.Mail = row.Mail || req.Effects.Mail
		row.SiteOffline = row.SiteOffline || req.Effects.SiteOffline
		row.Docker = row.Docker || req.Effects.Docker
		row.Reason = req.Reason
		row.Source = req.Source
		row.ContainedBy = req.ContainedBy
		row.MalwareEventID = req.MalwareEventID
		row.MalwareQuarantineID = req.MalwareQuarantineID
		row.UpdatedAt = now
	} else {
		row = &models.AccountContainment{
			UserID:              user.ID,
			Reason:              req.Reason,
			ContainedBy:         req.ContainedBy,
			Source:              req.Source,
			MalwareEventID:      req.MalwareEventID,
			MalwareQuarantineID: req.MalwareQuarantineID,
			Egress:              req.Effects.Egress,
			Cron:                req.Effects.Cron,
			Mail:                req.Effects.Mail,
			SiteOffline:         req.Effects.SiteOffline,
			Docker:              req.Effects.Docker,
			ContainedAt:         now,
			UpdatedAt:           now,
		}
	}

	if err := d.Containments.Upsert(ctx, row); err != nil {
		return Result{}, fmt.Errorf("upsert containment: %w", err)
	}

	var warnings []string
	if d.Apply != nil {
		warnings = d.Apply(ctx)
	} else {
		warnings = []string{"apply_skipped: not wired"}
	}

	return Result{Containment: row, Warnings: warnings}, nil
}

func Release(ctx context.Context, d Deps, user *models.User, effects *Effects) (Result, error) {
	if user == nil {
		return Result{}, ErrNoUser
	}

	row, err := d.Containments.Get(ctx, user.ID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return Result{}, nil
		}
		return Result{}, fmt.Errorf("get containment: %w", err)
	}

	if effects == nil {
		if err := d.Containments.Delete(ctx, user.ID); err != nil {
			return Result{}, fmt.Errorf("delete containment: %w", err)
		}
		var warnings []string
		if d.Apply != nil {
			warnings = d.Apply(ctx)
		} else {
			warnings = []string{"apply_skipped: not wired"}
		}
		return Result{Released: true, Warnings: warnings}, nil
	}

	now := time.Now().UTC()

	if effects.Egress {
		row.Egress = false
	}
	if effects.Cron {
		row.Cron = false
	}
	if effects.Mail {
		row.Mail = false
	}
	if effects.SiteOffline {
		row.SiteOffline = false
	}
	if effects.Docker {
		row.Docker = false
	}
	row.UpdatedAt = now

	if !row.Egress && !row.Cron && !row.Mail && !row.SiteOffline && !row.Docker {
		if err := d.Containments.Delete(ctx, user.ID); err != nil {
			return Result{}, fmt.Errorf("delete containment: %w", err)
		}
		var warnings []string
		if d.Apply != nil {
			warnings = d.Apply(ctx)
		} else {
			warnings = []string{"apply_skipped: not wired"}
		}
		return Result{Released: true, Warnings: warnings}, nil
	}

	if err := d.Containments.Upsert(ctx, row); err != nil {
		return Result{}, fmt.Errorf("upsert containment: %w", err)
	}

	var warnings []string
	if d.Apply != nil {
		warnings = d.Apply(ctx)
	} else {
		warnings = []string{"apply_skipped: not wired"}
	}

	return Result{Containment: row, Warnings: warnings}, nil
}

func Get(ctx context.Context, d Deps, userID string) (*models.AccountContainment, error) {
	row, err := d.Containments.Get(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("get containment: %w", err)
	}
	return row, nil
}
