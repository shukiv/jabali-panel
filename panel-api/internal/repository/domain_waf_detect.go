package repository

import (
	"context"
	"fmt"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func (r *domainRepo) SetWafDetect(ctx context.Context, id string, on bool) error {
	res := r.db.WithContext(ctx).Model(&models.Domain{}).Where("id = ?", id).
		Updates(map[string]any{"waf_detect": on, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return fmt.Errorf("set domain WAF detection-only: %w", translate(res.Error))
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *domainRepo) ListWafDetectNames(ctx context.Context) ([]string, error) {
	var names []string
	if err := r.db.WithContext(ctx).Model(&models.Domain{}).Where("waf_detect = ?", true).
		Order("name asc").Pluck("name", &names).Error; err != nil {
		return nil, fmt.Errorf("list domain WAF detection-only names: %w", err)
	}
	return names, nil
}
