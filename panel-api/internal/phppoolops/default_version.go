// default_version.go - the one place that moves a user's default PHP pool to
// another version (GH #2698). Used by the CLI (`jabali php pool set`,
// `jabali php version default`), the admin API (POST
// /admin/php/versions/:version/default) and the domain PHP settings path.

package phppoolops

import (
	"context"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// FallbackDefaultPHPVersion is the version the reconciler gives a new default
// pool when server_settings has no default (ReconcilePHPPools).
const FallbackDefaultPHPVersion = "8.4"

var supportedPHPVersions = []string{"7.4", "8.0", "8.1", "8.2", "8.3", "8.4", "8.5", "8.6"}

// IsSupportedPHPVersion reports whether v is a PHP version Jabali can run.
func IsSupportedPHPVersion(v string) bool {
	for _, s := range supportedPHPVersions {
		if s == v {
			return true
		}
	}
	return false
}

// VersionState is one row of the agent's php.version.status reply. Only the
// fields the default-version checks read are listed.
type VersionState struct {
	Version    string `json:"version"`
	Installed  bool   `json:"installed"`
	FPMRunning bool   `json:"fpm_running"`
}

// ReadyForDefault reports whether version is installed and running its FPM
// master, the condition for making it the server default.
func ReadyForDefault(versions []VersionState, version string) bool {
	for _, v := range versions {
		if v.Version == version && v.Installed && v.FPMRunning {
			return true
		}
	}
	return false
}

// VersionPoolExistsError means the user already has a separate pool at Version
// (a per-domain pool, GH #329), so the default pool can't take that version
// until the separate pool is merged (uniq_user_phpver; JAB-174). Callers word
// their own message.
type VersionPoolExistsError struct {
	UserID  string
	Version string
	PoolID  string
}

func (e *VersionPoolExistsError) Error() string {
	return fmt.Sprintf("user %s already has a separate PHP %s pool (%s)", e.UserID, e.Version, e.PoolID)
}

// PoolVersionStore is the pool access SwitchDefaultPoolVersion needs.
type PoolVersionStore interface {
	FindByUserAndVersion(ctx context.Context, userID, phpVersion string) (*models.PHPPool, error)
	Update(ctx context.Context, p *models.PHPPool) error
}

// SwitchDefaultPoolVersion points pool at version and marks it pending. The
// reconciler re-renders only pending or error pools (ReconcilePHPPools skips
// active ones), so a change left at active never reaches disk. Returns
// *VersionPoolExistsError when the user has another pool at version.
func SwitchDefaultPoolVersion(ctx context.Context, pools PoolVersionStore, pool *models.PHPPool, version string) error {
	if pool.PHPVersion != version {
		other, err := pools.FindByUserAndVersion(ctx, pool.UserID, version)
		switch {
		case err == nil && other != nil && other.ID != pool.ID:
			return &VersionPoolExistsError{UserID: pool.UserID, Version: version, PoolID: other.ID}
		case err != nil && !errors.Is(err, repository.ErrNotFound):
			return fmt.Errorf("check existing pool for version %s: %w", version, err)
		}
	}
	pool.PHPVersion = version
	pool.Status = "pending"
	if err := pools.Update(ctx, pool); err != nil {
		return fmt.Errorf("update pool: %w", err)
	}
	return nil
}

// DefaultPoolStore is what the bulk move needs: the default-pool lister, switch
// store, and operation to merge a colliding versioned pool into the default.
type DefaultPoolStore interface {
	PoolVersionStore
	ListDefaultPools(ctx context.Context) ([]models.PHPPool, error)
	MergeVersionedIntoDefault(ctx context.Context, def *models.PHPPool, versionedID, version string) error
}

// UserFinder looks up the owner of a default pool.
type UserFinder interface {
	FindByID(ctx context.Context, id string) (*models.User, error)
}

// MovedAccount is one account whose default pool was switched.
type MovedAccount struct {
	UserID       string `json:"user_id"`
	Username     string `json:"username"`
	PoolID       string `json:"pool_id"`
	MergedPoolID string `json:"merged_pool_id,omitempty"`
}

// SkippedAccount is one account whose default pool was left on its version.
// Reason is one of: suspended, no_linux_account, user_not_found.
type SkippedAccount struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	Reason      string `json:"reason"`
	OtherPoolID string `json:"other_pool_id,omitempty"`
}

// MoveDefaultPools switches every account whose default pool is on from to to.
// Per-domain pools and default pools on other versions are not touched.
// Suspended accounts and accounts with no Linux user are skipped, so the move
// never changes an account's state. A user with a separate pool at to has that
// pool merged into the default. Any other error stops the move.
func MoveDefaultPools(ctx context.Context, pools DefaultPoolStore, users UserFinder, from, to string) (moved []MovedAccount, skipped []SkippedAccount, err error) {
	moved, skipped = []MovedAccount{}, []SkippedAccount{}
	if from == to {
		return moved, skipped, nil
	}
	defaults, err := pools.ListDefaultPools(ctx)
	if err != nil {
		return moved, skipped, fmt.Errorf("list default pools: %w", err)
	}
	for i := range defaults {
		pool := &defaults[i]
		if pool.PHPVersion != from {
			continue
		}
		user, uErr := users.FindByID(ctx, pool.UserID)
		if uErr != nil {
			if errors.Is(uErr, repository.ErrNotFound) {
				skipped = append(skipped, SkippedAccount{UserID: pool.UserID, Reason: "user_not_found"})
				continue
			}
			return moved, skipped, fmt.Errorf("load user %s: %w", pool.UserID, uErr)
		}
		name := ""
		if user.Username != nil {
			name = *user.Username
		}
		switch {
		case user.Suspended:
			skipped = append(skipped, SkippedAccount{UserID: user.ID, Username: name, Reason: "suspended"})
			continue
		case user.IsAdmin || name == "":
			skipped = append(skipped, SkippedAccount{UserID: user.ID, Username: name, Reason: "no_linux_account"})
			continue
		}
		if sErr := SwitchDefaultPoolVersion(ctx, pools, pool, to); sErr != nil {
			var ve *VersionPoolExistsError
			if errors.As(sErr, &ve) {
				if err := pools.MergeVersionedIntoDefault(ctx, pool, ve.PoolID, to); err != nil {
					return moved, skipped, fmt.Errorf("merge pool %s for user %s: %w", ve.PoolID, user.ID, err)
				}
				moved = append(moved, MovedAccount{UserID: user.ID, Username: name, PoolID: pool.ID, MergedPoolID: ve.PoolID})
				continue
			}
			return moved, skipped, fmt.Errorf("move user %s: %w", user.ID, sErr)
		}
		moved = append(moved, MovedAccount{UserID: user.ID, Username: name, PoolID: pool.ID})
	}
	return moved, skipped, nil
}

// DefaultVersionDeps are the stores SetServerDefault uses.
type DefaultVersionDeps struct {
	Settings repository.ServerSettingsRepository
	Pools    DefaultPoolStore
	Users    UserFinder
}

// SetServerDefault saves version as the server default PHP version. With
// moveExisting it first moves the accounts on the old default (the saved value,
// or FallbackDefaultPHPVersion when unset). The move runs before the save, so a
// failed request can be retried. The caller checks that version is supported,
// installed and running.
func SetServerDefault(ctx context.Context, deps DefaultVersionDeps, settings *models.ServerSettings, version string, moveExisting bool) (moved []MovedAccount, skipped []SkippedAccount, err error) {
	moved, skipped = []MovedAccount{}, []SkippedAccount{}
	if moveExisting {
		from := settings.DefaultPHPVersion
		if from == "" {
			from = FallbackDefaultPHPVersion
		}
		moved, skipped, err = MoveDefaultPools(ctx, deps.Pools, deps.Users, from, version)
		if err != nil {
			return moved, skipped, fmt.Errorf("move existing: %w", err)
		}
	}
	settings.DefaultPHPVersion = version
	if err := deps.Settings.Upsert(ctx, settings); err != nil {
		return moved, skipped, fmt.Errorf("save settings: %w", err)
	}
	return moved, skipped, nil
}

// CountDefaultPoolsByVersion counts the accounts whose default pool is on each
// version, for the admin page's confirmation prompt.
func CountDefaultPoolsByVersion(ctx context.Context, pools interface {
	ListDefaultPools(ctx context.Context) ([]models.PHPPool, error)
}) (map[string]int, error) {
	defaults, err := pools.ListDefaultPools(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, p := range defaults {
		counts[p.PHPVersion]++
	}
	return counts, nil
}
