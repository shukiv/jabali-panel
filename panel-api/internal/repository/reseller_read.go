package repository

import (
	"context"
	"strings"

	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ResellerReadRepository is the narrow read surface used by the admin API.
type ResellerReadRepository interface {
	Allocated(ctx context.Context, resellerID string) (models.ResellerAllocation, error)
	ListCustomers(ctx context.Context, resellerID string) ([]models.ResellerCustomer, error)
	ListCustomersPage(ctx context.Context, resellerID, search string, offset, limit int) ([]models.User, int64, error)
}

func (r *resellerRepo) ListCustomersPage(ctx context.Context, resellerID, search string, offset, limit int) ([]models.User, int64, error) {
	baseQuery := func() *gorm.DB {
		query := r.db.WithContext(ctx).Table("users AS c").
			Joins("JOIN users AS r ON r.id = c.parent_user_id").
			Where("c.parent_user_id = ? AND c.is_admin = 0 AND c.is_reseller = 0 AND r.is_reseller = 1 AND r.is_admin = 0", resellerID)
		if search != "" {
			escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(search)
			query = query.Where("(c.username LIKE ? ESCAPE '\\' OR c.email LIKE ? ESCAPE '\\')", "%"+escaped+"%", "%"+escaped+"%")
		}
		return query
	}
	var total int64
	if err := baseQuery().Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var users []models.User
	if err := baseQuery().Select("c.*").Order("c.username ASC, c.id ASC").Offset(offset).Limit(limit).Find(&users).Error; err != nil {
		return nil, 0, err
	}
	if users == nil {
		users = []models.User{}
	}
	return users, total, nil
}

// NewResellerReadRepository returns the reseller-specific admin read queries.
func NewResellerReadRepository(db *gorm.DB) ResellerReadRepository { return &resellerRepo{db: db} }

type resellerReadRow struct {
	Accounts    int64  `gorm:"column:accounts"`
	DiskMB      uint64 `gorm:"column:disk_mb"`
	BandwidthMB uint64 `gorm:"column:bandwidth_mb"`
}

// Allocated must match the account filter and package sums used by checkAllocation.
func (r *resellerRepo) Allocated(ctx context.Context, resellerID string) (models.ResellerAllocation, error) {
	var row resellerReadRow
	err := r.db.WithContext(ctx).Table("users AS u").
		Select("COUNT(*) AS accounts, COALESCE(SUM(hp.disk_quota_mb), 0) AS disk_mb, COALESCE(SUM(hp.bandwidth_quota_mb), 0) AS bandwidth_mb").
		Joins("JOIN hosting_packages AS hp ON hp.id = u.package_id").
		Where("u.parent_user_id = ? AND u.is_admin = 0 AND u.is_reseller = 0", resellerID).
		Scan(&row).Error
	return models.ResellerAllocation{Accounts: row.Accounts, DiskMB: row.DiskMB, BandwidthMB: row.BandwidthMB}, err
}

func (r *resellerRepo) ListCustomers(ctx context.Context, resellerID string) ([]models.ResellerCustomer, error) {
	var customers []models.ResellerCustomer
	err := r.db.WithContext(ctx).Table("users AS u").
		Select("u.id, u.username, u.package_id, hp.name AS package_name, u.suspended, u.suspended_with_reseller").
		Joins("LEFT JOIN hosting_packages AS hp ON hp.id = u.package_id").
		Where("u.parent_user_id = ? AND u.is_admin = 0 AND u.is_reseller = 0", resellerID).
		Order("u.username ASC, u.id ASC").Scan(&customers).Error
	if customers == nil {
		customers = []models.ResellerCustomer{}
	}
	return customers, err
}

var _ ResellerReadRepository = (*resellerRepo)(nil)
