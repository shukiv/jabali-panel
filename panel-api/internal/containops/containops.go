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

// hasUnsupported names the first requested effect this build cannot apply.
// Every effect is supported now; it stays as the gate for any new one.
func (e Effects) hasUnsupported() string {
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
	// SiteOffline takes the account's domains and apps offline; SiteOnline
	// brings back what only the containment held. See NewSiteEffects.
	SiteOffline func(ctx context.Context, userID string) []string
	SiteOnline  func(ctx context.Context, userID string) []string
	// HoldCron takes the account's cron timers off the host (suspendops.HoldCron).
	HoldCron func(ctx context.Context, userID, username string) []string
	// ReleaseRootCron starts the account's old root cron jobs again
	// (suspendops.ReleaseRootCron). Called only when neither a suspension nor
	// a cron containment still holds them.
	ReleaseRootCron func(ctx context.Context, userID string) []string
	// HoldWorkers stops the account's background workers (workerops.HoldWorkers).
	HoldWorkers func(ctx context.Context, userID, username string) []string
	// ReleaseWorkers applies them again (workerops.ReleaseWorkers), which starts
	// nothing while a suspension or a cron containment still holds.
	ReleaseWorkers func(ctx context.Context, userID string) []string
	// DockerStop / DockerStart carry the Docker effect (see docker.go).
	DockerStop  func(ctx context.Context, userID string) []string
	DockerStart func(ctx context.Context, userID string) []string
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

	if req.Effects.Egress && d.EgressPolicies != nil {
		state, _ := egressops.SeedState(egressops.DefaultModePath)
		if err := d.EgressPolicies.EnsureDefault(ctx, user.ID, state); err != nil {
			return Result{}, fmt.Errorf("ensure egress policy: %w", err)
		}
	}

	now := time.Now().UTC()

	row := &models.AccountContainment{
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

	result, err := d.Containments.MergeEffects(ctx, row)
	if err != nil {
		return Result{}, fmt.Errorf("merge containment effects: %w", err)
	}

	var warnings []string
	if d.Apply != nil {
		warnings = d.Apply(ctx)
	} else {
		warnings = []string{"apply_skipped: not wired"}
	}
	warnings = append(warnings, siteOffline(ctx, d, req.Effects, user.ID)...)
	warnings = append(warnings, containCron(ctx, d, user, req.Effects)...)
	if req.Effects.Docker {
		warnings = append(warnings, dockerStop(ctx, d, user.ID)...)
	}

	return Result{Containment: result, Warnings: warnings}, nil
}

func Release(ctx context.Context, d Deps, user *models.User, effects *Effects) (Result, error) {
	if user == nil {
		return Result{}, ErrNoUser
	}

	var ce *repository.ClearableEffects
	if effects != nil {
		ce = &repository.ClearableEffects{
			Egress:      effects.Egress,
			Cron:        effects.Cron,
			Mail:        effects.Mail,
			SiteOffline: effects.SiteOffline,
			Docker:      effects.Docker,
		}
	}

	released, err := d.Containments.ClearEffects(ctx, user.ID, ce)
	if err != nil {
		return Result{}, fmt.Errorf("clear containment effects: %w", err)
	}

	siteWarns := siteOnline(ctx, d, effects, user.ID)

	if released {
		var warnings []string
		if d.Apply != nil {
			warnings = d.Apply(ctx)
		} else {
			warnings = []string{"apply_skipped: not wired"}
		}
		warnings = append(warnings, releaseCron(ctx, d, user, effects)...)
		if clearsDocker(effects) {
			warnings = append(warnings, dockerRelease(ctx, d, user.ID)...)
		}
		return Result{Released: true, Warnings: append(warnings, siteWarns...)}, nil
	}

	if effects == nil {
		// Not contained; nothing to do.
		return Result{Warnings: siteWarns}, nil
	}

	// Partial release — fetch the remaining row.
	row, err := d.Containments.Get(ctx, user.ID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return Result{}, nil
		}
		return Result{}, fmt.Errorf("get containment after partial release: %w", err)
	}

	var warnings []string
	if d.Apply != nil {
		warnings = d.Apply(ctx)
	} else {
		warnings = []string{"apply_skipped: not wired"}
	}
	warnings = append(warnings, releaseCron(ctx, d, user, effects)...)
	if clearsDocker(effects) {
		warnings = append(warnings, dockerRelease(ctx, d, user.ID)...)
	}

	return Result{Containment: row, Warnings: append(warnings, siteWarns...)}, nil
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
