package repository

import (
	"context"
	"errors"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"gorm.io/gorm"
)

type WPRepairRunRepository interface {
	Create(context.Context, *models.WPRepairRun) error
	Update(context.Context, *models.WPRepairRun) error
	LatestForInstall(context.Context, string) (*models.WPRepairRun, error)
	Prune(context.Context, string, int) error
}

type wpRepairRunRepo struct{ db *gorm.DB }

func NewWPRepairRunRepository(db *gorm.DB) WPRepairRunRepository { return &wpRepairRunRepo{db: db} }
func (r *wpRepairRunRepo) Create(ctx context.Context, run *models.WPRepairRun) error {
	return r.db.WithContext(ctx).Create(run).Error
}
func (r *wpRepairRunRepo) Update(ctx context.Context, run *models.WPRepairRun) error {
	return r.db.WithContext(ctx).Save(run).Error
}
func (r *wpRepairRunRepo) LatestForInstall(ctx context.Context, installID string) (*models.WPRepairRun, error) {
	var run models.WPRepairRun
	err := r.db.WithContext(ctx).Where("install_id = ?", installID).Order("created_at DESC, id DESC").First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}
func (r *wpRepairRunRepo) Prune(ctx context.Context, installID string, keep int) error {
	var old []string
	err := r.db.WithContext(ctx).Model(&models.WPRepairRun{}).Where("install_id = ?", installID).Order("created_at DESC, id DESC").Offset(keep).Limit(1000).Pluck("id", &old).Error
	if err != nil || len(old) == 0 {
		return err
	}
	return r.db.WithContext(ctx).Where("id IN ?", old).Delete(&models.WPRepairRun{}).Error
}
