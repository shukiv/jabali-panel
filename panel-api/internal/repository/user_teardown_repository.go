package repository

import (
	"context"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// UserTeardownRepository persists OS-account teardown tombstones.
type UserTeardownRepository interface {
	DeleteUserAndEnsure(ctx context.Context, userID, username string, uid uint32) error
	List(ctx context.Context) ([]models.UserTeardown, error)
	Delete(ctx context.Context, username string) error
	MarkAttempt(ctx context.Context, username, lastError string) error
}

type userTeardownRepo struct{ db *gorm.DB }

func NewUserTeardownRepository(db *gorm.DB) UserTeardownRepository {
	return &userTeardownRepo{db: db}
}

func (r *userTeardownRepo) DeleteUserAndEnsure(ctx context.Context, userID, username string, uid uint32) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row := &models.UserTeardown{Username: username, LinuxUID: uid, CreatedAt: time.Now().UTC()}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "username"}}, DoUpdates: clause.Assignments(map[string]any{
			"linux_uid": row.LinuxUID, "attempts": 0, "last_error": "", "last_attempt_at": nil, "created_at": row.CreatedAt,
		})}).Create(row).Error; err != nil {
			return err
		}
		return tx.Delete(&models.User{}, "id = ?", userID).Error
	})
}

func (r *userTeardownRepo) List(ctx context.Context) ([]models.UserTeardown, error) {
	var rows []models.UserTeardown
	err := r.db.WithContext(ctx).Order("created_at").Find(&rows).Error
	return rows, err
}

func (r *userTeardownRepo) Delete(ctx context.Context, username string) error {
	return r.db.WithContext(ctx).Where("username = ?", username).Delete(&models.UserTeardown{}).Error
}

func (r *userTeardownRepo) MarkAttempt(ctx context.Context, username, lastError string) error {
	if len(lastError) > 1024 {
		lastError = textcut.Bytes(lastError, 1024)
	}
	return r.db.WithContext(ctx).Model(&models.UserTeardown{}).Where("username = ?", username).Updates(map[string]any{
		"attempts": gorm.Expr("attempts + 1"), "last_error": lastError, "last_attempt_at": time.Now().UTC(),
	}).Error
}
