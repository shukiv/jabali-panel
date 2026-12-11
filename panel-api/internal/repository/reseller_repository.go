package repository

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ErrResellerIDRequired is returned by the reseller writes when the reseller
// id is empty.
var ErrResellerIDRequired = errors.New("repository: reseller id is required")

// ErrPackageIDRequired is returned by SetAllowedPackages for an empty package id.
var ErrPackageIDRequired = errors.New("repository: package id is required")

// ResellerRepository reads and writes reseller lite data (migration 000364):
// a reseller's totals, the packages it may give its customers, and which
// accounts are its customers.
type ResellerRepository interface {
	// GetQuota returns the reseller's totals. No row = a zero quota (nothing
	// allowed) and a nil error.
	GetQuota(ctx context.Context, resellerID string) (models.ResellerQuota, error)
	// SetQuota writes the reseller's totals, creating the row or replacing it.
	SetQuota(ctx context.Context, q models.ResellerQuota) error
	// AllowedPackages returns the ids of the packages the reseller may give,
	// sorted; [] when none.
	AllowedPackages(ctx context.Context, resellerID string) ([]string, error)
	// SetAllowedPackages replaces the reseller's allowed packages with ids, in
	// one transaction. An empty ids clears them.
	SetAllowedPackages(ctx context.Context, resellerID string, ids []string) error
	// IsCustomerOf reports whether userID is a customer of resellerID: the
	// account's parent is resellerID, it is neither an admin nor a reseller,
	// and resellerID is a reseller and not an admin. Empty ids = false.
	IsCustomerOf(ctx context.Context, resellerID, userID string) (bool, error)
	// CustomerIDs returns the reseller's customers (same rule as
	// IsCustomerOf), sorted; [] when none.
	CustomerIDs(ctx context.Context, resellerID string) ([]string, error)
	// CountCustomers counts the reseller's customers (same rule as
	// IsCustomerOf).
	CountCustomers(ctx context.Context, resellerID string) (int64, error)
}

type resellerRepo struct{ db *gorm.DB }

// NewResellerRepository returns a ResellerRepository backed by the given GORM handle.
func NewResellerRepository(db *gorm.DB) ResellerRepository { return &resellerRepo{db: db} }

func (r *resellerRepo) GetQuota(ctx context.Context, resellerID string) (models.ResellerQuota, error) {
	zero := models.ResellerQuota{ResellerID: resellerID}
	if resellerID == "" {
		return zero, nil
	}
	var q models.ResellerQuota
	err := r.db.WithContext(ctx).Where("reseller_id = ?", resellerID).Take(&q).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return zero, nil
	}
	if err != nil {
		return zero, fmt.Errorf("get reseller quota: %w", translate(err))
	}
	return q, nil
}

func (r *resellerRepo) SetQuota(ctx context.Context, q models.ResellerQuota) error {
	if q.ResellerID == "" {
		return ErrResellerIDRequired
	}
	// Explicit assignments: a 0 (nothing allowed) must overwrite an old value.
	err := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "reseller_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"max_accounts", "max_disk_mb", "max_bandwidth_mb"}),
	}).Create(&q).Error
	if err != nil {
		return fmt.Errorf("set reseller quota: %w", translate(err))
	}
	return nil
}

func (r *resellerRepo) AllowedPackages(ctx context.Context, resellerID string) ([]string, error) {
	out := []string{}
	if resellerID == "" {
		return out, nil
	}
	var ids []string
	if err := r.db.WithContext(ctx).Model(&models.ResellerPackage{}).
		Where("reseller_id = ?", resellerID).
		Order("package_id").
		Pluck("package_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list reseller packages: %w", translate(err))
	}
	return append(out, ids...), nil
}

func (r *resellerRepo) SetAllowedPackages(ctx context.Context, resellerID string, ids []string) error {
	if resellerID == "" {
		return ErrResellerIDRequired
	}
	seen := make(map[string]bool, len(ids))
	rows := make([]models.ResellerPackage, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			return ErrPackageIDRequired
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		rows = append(rows, models.ResellerPackage{ResellerID: resellerID, PackageID: id})
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("reseller_id = ?", resellerID).Delete(&models.ResellerPackage{}).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.Create(&rows).Error
	})
	if err != nil {
		return fmt.Errorf("set reseller packages: %w", translate(err))
	}
	return nil
}

// customersOf scopes users (as c) to resellerID's customers. The join on the
// parent row (as r) makes the reseller's own flags part of the rule, so a
// demoted reseller or an admin has no customers.
func (r *resellerRepo) customersOf(ctx context.Context, resellerID string) *gorm.DB {
	return r.db.WithContext(ctx).Table("users AS c").
		Joins("JOIN users AS r ON r.id = c.parent_user_id").
		Where("c.parent_user_id = ? AND c.is_admin = ? AND c.is_reseller = ? AND r.is_reseller = ? AND r.is_admin = ?",
			resellerID, false, false, true, false)
}

func (r *resellerRepo) IsCustomerOf(ctx context.Context, resellerID, userID string) (bool, error) {
	if resellerID == "" || userID == "" {
		return false, nil
	}
	var n int64
	if err := r.customersOf(ctx, resellerID).Where("c.id = ?", userID).Count(&n).Error; err != nil {
		return false, fmt.Errorf("check reseller customer: %w", translate(err))
	}
	return n > 0, nil
}

func (r *resellerRepo) CustomerIDs(ctx context.Context, resellerID string) ([]string, error) {
	out := []string{}
	if resellerID == "" {
		return out, nil
	}
	var ids []string
	if err := r.customersOf(ctx, resellerID).Order("c.id").Pluck("c.id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list reseller customers: %w", translate(err))
	}
	return append(out, ids...), nil
}

func (r *resellerRepo) CountCustomers(ctx context.Context, resellerID string) (int64, error) {
	if resellerID == "" {
		return 0, nil
	}
	var n int64
	if err := r.customersOf(ctx, resellerID).Count(&n).Error; err != nil {
		return 0, fmt.Errorf("count reseller customers: %w", translate(err))
	}
	return n, nil
}
