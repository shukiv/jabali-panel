package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// WPIntegrityRunRepository persists WordPress file integrity check runs.
type WPIntegrityRunRepository interface {
	Create(ctx context.Context, run *models.WPIntegrityRun) error
	Update(ctx context.Context, run *models.WPIntegrityRun) error
	// LatestForInstall returns the most recent run, or ErrNotFound.
	LatestForInstall(ctx context.Context, installID string) (*models.WPIntegrityRun, error)
	// Prune keeps the newest keep runs of an install and deletes the rest.
	Prune(ctx context.Context, installID string, keep int) error
}

type wpIntegrityRunRepo struct{ db *gorm.DB }

func NewWPIntegrityRunRepository(db *gorm.DB) WPIntegrityRunRepository {
	return &wpIntegrityRunRepo{db: db}
}

func (r *wpIntegrityRunRepo) Create(ctx context.Context, run *models.WPIntegrityRun) error {
	return r.db.WithContext(ctx).Create(run).Error
}

func (r *wpIntegrityRunRepo) Update(ctx context.Context, run *models.WPIntegrityRun) error {
	return r.db.WithContext(ctx).Save(run).Error
}

// Run ids are ULIDs, so id breaks a tie between runs started the same second.
func (r *wpIntegrityRunRepo) LatestForInstall(ctx context.Context, installID string) (*models.WPIntegrityRun, error) {
	var run models.WPIntegrityRun
	err := r.db.WithContext(ctx).
		Where("install_id = ?", installID).
		Order("created_at DESC, id DESC").
		First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (r *wpIntegrityRunRepo) Prune(ctx context.Context, installID string, keep int) error {
	var old []string
	err := r.db.WithContext(ctx).Model(&models.WPIntegrityRun{}).
		Where("install_id = ?", installID).
		Order("created_at DESC, id DESC").
		Offset(keep).Limit(1000).
		Pluck("id", &old).Error
	if err != nil || len(old) == 0 {
		return err
	}
	return r.db.WithContext(ctx).Where("id IN ?", old).Delete(&models.WPIntegrityRun{}).Error
}
