package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// PHPPoolRepository defines data access for PHP-FPM pools.
type PHPPoolRepository interface {
	Create(ctx context.Context, p *models.PHPPool) error
	FindByID(ctx context.Context, id string) (*models.PHPPool, error)
	// FindByUserID returns the FIRST pool owned by the user (legacy
	// helper for paths that predate per-version multi-pool — M35.8
	// keeps it for backward compat but new code should prefer
	// FindByUserAndVersion + the per-version pool model).
	FindByUserID(ctx context.Context, userID string) (*models.PHPPool, error)
	// FindByUserAndVersion looks up the (user, php_version) pool —
	// composite unique key as of migration 000129. Returns
	// ErrNotFound when the pair doesn't exist yet.
	FindByUserAndVersion(ctx context.Context, userID, phpVersion string) (*models.PHPPool, error)
	// ListByUserID returns ALL pools owned by the user, ordered by created_at
	// ASC (GH #329 multi-pool). The first element is the user's default pool
	// (slug == username, the legacy /run/php/jabali-<user> socket); the rest
	// are per-version pools. Returns an empty slice when the user has none.
	ListByUserID(ctx context.Context, userID string) ([]models.PHPPool, error)
	// ListDefaultPools returns each user's default pool (the FindByUserID row),
	// one per user, ordered by user_id. Used by the bulk default-version move
	// (GH #2698).
	ListDefaultPools(ctx context.Context) ([]models.PHPPool, error)
	// MergeVersionedIntoDefault rebinds domains and removes one same-user
	// versioned pool before moving the default row to that version. The
	// versioned pool's INI overrides move onto the default pool; for a
	// directive set on both, the versioned pool's row wins. carried lists
	// every directive moved, replaced the ones that replaced a default-pool
	// row (both sorted).
	MergeVersionedIntoDefault(ctx context.Context, def *models.PHPPool, versionedID, version string) (carried, replaced []string, err error)
	ListAll(ctx context.Context, opts ListOptions) ([]models.PHPPool, int64, error)
	Update(ctx context.Context, p *models.PHPPool) error
	Delete(ctx context.Context, id string) error
	SetStatus(ctx context.Context, id, status string, lastErr *string) error
}

type phpPoolRepo struct{ db *gorm.DB }

func NewPHPPoolRepository(db *gorm.DB) PHPPoolRepository {
	return &phpPoolRepo{db: db}
}

func (r *phpPoolRepo) Create(ctx context.Context, p *models.PHPPool) error {
	return r.db.WithContext(ctx).Create(p).Error
}

func (r *phpPoolRepo) FindByID(ctx context.Context, id string) (*models.PHPPool, error) {
	var pool models.PHPPool
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&pool).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &pool, nil
}

func (r *phpPoolRepo) FindByUserID(ctx context.Context, userID string) (*models.PHPPool, error) {
	var pool models.PHPPool
	// The DEFAULT pool is the earliest-created row (slug == username) — the same
	// "pools[0]" convention domain_php_pool.go / reconcileVersionedPHPPools use.
	// JAB-388: order by created_at ASC to MATCH ListByUserID exactly (they used
	// to disagree — id ASC here vs created_at ASC there — so with two rows the
	// default-pool machinery and the versioned machinery could pick DIFFERENT
	// rows as the default and fight over the master include / user-phpver). The
	// id ASC tiebreak keeps it deterministic on a created_at tie, preserving the
	// JAB-174 guarantee that a later duplicate row can never win this lookup.
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at ASC, id ASC").First(&pool).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &pool, nil
}

func (r *phpPoolRepo) FindByUserAndVersion(ctx context.Context, userID, phpVersion string) (*models.PHPPool, error) {
	var pool models.PHPPool
	if err := r.db.WithContext(ctx).Where("user_id = ? AND php_version = ?", userID, phpVersion).First(&pool).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &pool, nil
}

func (r *phpPoolRepo) ListByUserID(ctx context.Context, userID string) ([]models.PHPPool, error) {
	var pools []models.PHPPool
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		// JAB-388: created_at ASC, id ASC — deterministic even on a created_at
		// tie, and identical to FindByUserID so both agree on pools[0]=default.
		Order("created_at ASC, id ASC").
		Find(&pools).Error; err != nil {
		return nil, err
	}
	return pools, nil
}

func (r *phpPoolRepo) ListDefaultPools(ctx context.Context) ([]models.PHPPool, error) {
	var pools []models.PHPPool
	// Keep a row only when no earlier row exists for its user, with the same
	// created_at ASC, id ASC order as FindByUserID. No caller input reaches SQL.
	if err := r.db.WithContext(ctx).
		Where("NOT EXISTS (SELECT 1 FROM php_pools q WHERE q.user_id = php_pools.user_id AND " +
			"(q.created_at < php_pools.created_at OR (q.created_at = php_pools.created_at AND q.id < php_pools.id)))").
		Order("user_id ASC").
		Find(&pools).Error; err != nil {
		return nil, err
	}
	return pools, nil
}

func (r *phpPoolRepo) ListAll(ctx context.Context, opts ListOptions) ([]models.PHPPool, int64, error) {
	var pools []models.PHPPool
	var total int64

	q := r.db.WithContext(ctx)

	// Count total rows
	if err := q.Model(&models.PHPPool{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	// Apply pagination
	if opts.Limit > 0 {
		q = q.Limit(opts.Limit)
	}
	if opts.Offset > 0 {
		q = q.Offset(opts.Offset)
	}

	// Default sort by created_at DESC
	q = q.Order("created_at DESC")

	if err := q.Find(&pools).Error; err != nil {
		return nil, 0, err
	}

	return pools, total, nil
}

func (r *phpPoolRepo) Update(ctx context.Context, p *models.PHPPool) error {
	return r.db.WithContext(ctx).Save(p).Error
}

func (r *phpPoolRepo) MergeVersionedIntoDefault(ctx context.Context, def *models.PHPPool, versionedID, version string) (carried, replaced []string, err error) {
	if def == nil {
		return nil, nil, errors.New("merge versioned PHP pool: default pool is nil")
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.Domain{}).Where("php_pool_id = ?", versionedID).
			UpdateColumn("php_pool_id", def.ID).Error; err != nil {
			return fmt.Errorf("rebind domains from pool %s: %w", versionedID, err)
		}
		// Move the INI overrides before the pool delete: ON DELETE CASCADE
		// would drop them. The versioned pool's row wins for a directive set
		// on both; the match runs in SQL to follow the column's collation.
		if err := tx.Model(&models.PHPPoolIniOverride{}).Where("pool_id = ?", versionedID).
			Order("directive").Pluck("directive", &carried).Error; err != nil {
			return fmt.Errorf("list ini overrides for pool %s: %w", versionedID, err)
		}
		if len(carried) > 0 {
			if err := tx.Model(&models.PHPPoolIniOverride{}).Where("pool_id = ? AND directive IN ?", def.ID, carried).
				Order("directive").Pluck("directive", &replaced).Error; err != nil {
				return fmt.Errorf("list ini overrides for pool %s: %w", def.ID, err)
			}
			if len(replaced) > 0 {
				if err := tx.Where("pool_id = ? AND directive IN ?", def.ID, replaced).
					Delete(&models.PHPPoolIniOverride{}).Error; err != nil {
					return fmt.Errorf("delete replaced ini overrides for pool %s: %w", def.ID, err)
				}
			}
			if err := tx.Model(&models.PHPPoolIniOverride{}).Where("pool_id = ?", versionedID).
				UpdateColumn("pool_id", def.ID).Error; err != nil {
				return fmt.Errorf("move ini overrides from pool %s: %w", versionedID, err)
			}
		}
		result := tx.Where("id = ? AND user_id = ? AND id <> ?", versionedID, def.UserID, def.ID).
			Delete(&models.PHPPool{})
		if result.Error != nil {
			return fmt.Errorf("delete merged PHP pool %s: %w", versionedID, result.Error)
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("delete merged PHP pool %s: expected one row, deleted %d", versionedID, result.RowsAffected)
		}
		if err := tx.Model(&models.PHPPool{}).Where("id = ?", def.ID).Updates(map[string]any{
			"php_version": version,
			"status":      "pending",
			"last_error":  nil,
			"updated_at":  time.Now(),
		}).Error; err != nil {
			return fmt.Errorf("update default PHP pool %s: %w", def.ID, err)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("merge versioned PHP pool %s into default %s: %w", versionedID, def.ID, err)
	}
	def.PHPVersion = version
	def.Status = "pending"
	def.LastError = nil
	return carried, replaced, nil
}

func (r *phpPoolRepo) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&models.PHPPool{}).Error
}

func (r *phpPoolRepo) SetStatus(ctx context.Context, id, status string, lastErr *string) error {
	return r.db.WithContext(ctx).Model(&models.PHPPool{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{
			"status":     status,
			"last_error": lastErr,
		}).Error
}
