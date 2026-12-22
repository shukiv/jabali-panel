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
	MergeEffects(ctx context.Context, row *models.AccountContainment) (*models.AccountContainment, error)
	ClearEffects(ctx context.Context, userID string, effects *ClearableEffects) (released bool, err error)
}

// ClearableEffects names the containment flags to clear. Nil means clear all
// (delete the row). Individual booleans control which flag is set to 0.
type ClearableEffects struct {
	Egress      bool
	Cron        bool
	Mail        bool
	SiteOffline bool
	Docker      bool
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

func (r *accountContainmentRepo) MergeEffects(ctx context.Context, row *models.AccountContainment) (*models.AccountContainment, error) {
	err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "user_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"egress":                clause.Expr{SQL: "egress OR VALUES(egress)"},
				"cron":                  clause.Expr{SQL: "cron OR VALUES(cron)"},
				"mail":                  clause.Expr{SQL: "mail OR VALUES(mail)"},
				"site_offline":          clause.Expr{SQL: "site_offline OR VALUES(site_offline)"},
				"docker":                clause.Expr{SQL: "docker OR VALUES(docker)"},
				"reason":                clause.Expr{SQL: "VALUES(reason)"},
				"contained_by":          clause.Expr{SQL: "VALUES(contained_by)"},
				"source":                clause.Expr{SQL: "VALUES(source)"},
				"malware_event_id":      clause.Expr{SQL: "VALUES(malware_event_id)"},
				"malware_quarantine_id": clause.Expr{SQL: "VALUES(malware_quarantine_id)"},
				"updated_at":            clause.Expr{SQL: "VALUES(updated_at)"},
			}),
		}).
		Create(row).Error
	if err != nil {
		return nil, translate(err)
	}
	return r.Get(ctx, row.UserID)
}

func (r *accountContainmentRepo) ClearEffects(ctx context.Context, userID string, effects *ClearableEffects) (bool, error) {
	if effects == nil {
		res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&models.AccountContainment{})
		if res.Error != nil {
			return false, translate(res.Error)
		}
		return res.RowsAffected > 0, nil
	}

	sets := map[string]any{}
	if effects.Egress {
		sets["egress"] = 0
	}
	if effects.Cron {
		sets["cron"] = 0
	}
	if effects.Mail {
		sets["mail"] = 0
	}
	if effects.SiteOffline {
		sets["site_offline"] = 0
	}
	if effects.Docker {
		sets["docker"] = 0
	}
	if len(sets) == 0 {
		return false, nil
	}

	res := r.db.WithContext(ctx).Model(&models.AccountContainment{}).
		Where("user_id = ?", userID).
		Updates(sets)
	if res.Error != nil {
		return false, translate(res.Error)
	}

	dr := r.db.WithContext(ctx).
		Where("user_id = ? AND egress = 0 AND cron = 0 AND mail = 0 AND site_offline = 0 AND docker = 0", userID).
		Delete(&models.AccountContainment{})
	if dr.Error != nil {
		return false, translate(dr.Error)
	}

	return dr.RowsAffected > 0, nil
}
