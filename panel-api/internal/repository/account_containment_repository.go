package repository

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type AccountContainmentRepository interface {
	Get(ctx context.Context, userID string) (*models.AccountContainment, error)
	Upsert(ctx context.Context, c *models.AccountContainment) error
	Delete(ctx context.Context, userID string) error
	ListAll(ctx context.Context) ([]models.AccountContainment, error)
}

type accountContainmentRepo struct{ db *gorm.DB }

func NewAccountContainmentRepository(db *gorm.DB) AccountContainmentRepository {
	return &accountContainmentRepo{db: db}
}

func (r *accountContainmentRepo) Get(ctx context.Context, userID string) (*models.AccountContainment, error) {
	var row models.AccountContainment
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).First(&row).Error; err != nil {
		return nil, translate(err)
	}
	return &row, nil
}

func (r *accountContainmentRepo) Upsert(ctx context.Context, c *models.AccountContainment) error {
	err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "user_id"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"reason", "contained_by", "source",
				"malware_event_id", "malware_quarantine_id",
				"egress", "cron", "mail", "site_offline", "docker",
				"updated_at",
			}),
		}).
		Create(c).Error
	if err != nil {
		return translate(err)
	}
	return nil
}

func (r *accountContainmentRepo) Delete(ctx context.Context, userID string) error {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&models.AccountContainment{})
	if res.Error != nil {
		return translate(res.Error)
	}
	return nil
}

func (r *accountContainmentRepo) ListAll(ctx context.Context) ([]models.AccountContainment, error) {
	var rows []models.AccountContainment
	if err := r.db.WithContext(ctx).Order("user_id ASC").Find(&rows).Error; err != nil {
		return nil, translate(err)
	}
	return rows, nil
}
