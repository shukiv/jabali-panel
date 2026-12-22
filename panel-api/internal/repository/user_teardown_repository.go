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
	// DeleteUserAndEnsure deletes the user row and writes the teardown
	// tombstone in one transaction. contain is the containment the account
	// had (nil = not contained); it rides on the tombstone because the FK
	// cascade deletes the account_containments row with the user.
	DeleteUserAndEnsure(ctx context.Context, userID, username string, uid uint32, contain *TeardownContainment) error
	List(ctx context.Context) ([]models.UserTeardown, error)
	Delete(ctx context.Context, username string) error
	MarkAttempt(ctx context.Context, username, lastError string) error
}

// TeardownContainment is the containment a deleted user carried: egress and
// the mail domains held for it.
type TeardownContainment struct {
	Egress      bool
	MailDomains []string
}

type userTeardownRepo struct{ db *gorm.DB }

func NewUserTeardownRepository(db *gorm.DB) UserTeardownRepository {
	return &userTeardownRepo{db: db}
}

func (r *userTeardownRepo) DeleteUserAndEnsure(ctx context.Context, userID, username string, uid uint32, contain *TeardownContainment) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row := &models.UserTeardown{Username: username, LinuxUID: uid, CreatedAt: time.Now().UTC()}
		if contain != nil {
			row.ContainEgress = contain.Egress
			if len(contain.MailDomains) > 0 {
				row.ContainMailDomains = contain.MailDomains
			}
		}
		// The two containment columns take VALUES(col): a raw []string in an
		// Assignments map would bypass the column's JSON serializer.
		set := append(clause.Assignments(map[string]any{
			"linux_uid": row.LinuxUID, "attempts": 0, "last_error": "", "last_attempt_at": nil, "created_at": row.CreatedAt,
		}), clause.AssignmentColumns([]string{"contain_egress", "contain_mail_domains"})...)
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "username"}}, DoUpdates: set}).Create(row).Error; err != nil {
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
