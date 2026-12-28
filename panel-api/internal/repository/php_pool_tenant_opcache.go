package repository

import (
	"context"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// PHPPoolTenantOpcacheRepository is the tenant layer of a pool's OPcache
// settings (GH #2964), kept apart from the administrator's INI overrides.
type PHPPoolTenantOpcacheRepository interface {
	ListByPool(ctx context.Context, poolID string) ([]models.PHPPoolTenantOpcache, error)
	Upsert(ctx context.Context, poolID, directive, value, kind string) error
	Delete(ctx context.Context, poolID, directive string) error
}

type phpPoolTenantOpcacheRepo struct{ db *gorm.DB }

func NewPHPPoolTenantOpcacheRepository(db *gorm.DB) PHPPoolTenantOpcacheRepository {
	return &phpPoolTenantOpcacheRepo{db: db}
}

func (r *phpPoolTenantOpcacheRepo) ListByPool(ctx context.Context, poolID string) ([]models.PHPPoolTenantOpcache, error) {
	var rows []models.PHPPoolTenantOpcache
	if err := r.db.WithContext(ctx).Where("pool_id = ?", poolID).Order("created_at ASC, directive ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list tenant opcache: %w", err)
	}
	return rows, nil
}

func (r *phpPoolTenantOpcacheRepo) Upsert(ctx context.Context, poolID, directive, value, kind string) error {
	row := models.PHPPoolTenantOpcache{ID: ids.NewULID(), PoolID: poolID, Directive: directive, Value: value, Kind: kind}
	err := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "pool_id"}, {Name: "directive"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "kind", "updated_at"}),
	}).Create(&row).Error
	if err != nil {
		return fmt.Errorf("upsert tenant opcache: %w", err)
	}
	return nil
}

func (r *phpPoolTenantOpcacheRepo) Delete(ctx context.Context, poolID, directive string) error {
	if err := r.db.WithContext(ctx).Where("pool_id = ? AND directive = ?", poolID, directive).Delete(&models.PHPPoolTenantOpcache{}).Error; err != nil {
		return fmt.Errorf("delete tenant opcache: %w", err)
	}
	return nil
}
