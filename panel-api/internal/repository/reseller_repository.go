package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ErrResellerIDRequired is returned by the reseller writes when the reseller
// id is empty.
var ErrResellerIDRequired = errors.New("repository: reseller id is required")

// ErrPackageIDRequired is returned by SetAllowedPackages for an empty package id.
var ErrPackageIDRequired = errors.New("repository: package id is required")

var (
	ErrResellerNotEligible    = errors.New("repository: account is not an eligible reseller")
	ErrResellerCustomer       = errors.New("repository: account is a reseller customer")
	ErrCustomerAdmin          = errors.New("repository: customer is an admin")
	ErrCustomerReseller       = errors.New("repository: customer is a reseller")
	ErrCustomerSelf           = errors.New("repository: reseller cannot be its own customer")
	ErrCustomerOtherParent    = errors.New("repository: customer already belongs to another reseller")
	ErrCustomerNeedsPackage   = errors.New("repository: customer needs a package")
	ErrPackageNotAllowed      = errors.New("repository: package is not allowed by reseller")
	ErrPackageIsResellerOwned = errors.New("repository: reseller-owned package cannot be an allowed base")
	ErrQuotaAccounts          = errors.New("repository: reseller account quota exceeded")
	ErrQuotaDisk              = errors.New("repository: reseller disk quota exceeded")
	ErrQuotaBandwidth         = errors.New("repository: reseller bandwidth quota exceeded")
	ErrPackageUnlimited       = errors.New("repository: package has an unlimited reseller resource")
	ErrResellerSuspended      = errors.New("repository: reseller is suspended")
)

// ResellerRepository reads and writes reseller lite data (migration 000364):
// a reseller's totals, the packages it may give its customers, and which
// accounts are its customers.
type ResellerRepository interface {
	SetIsReseller(ctx context.Context, id string, enabled bool) error
	SetParent(ctx context.Context, id string, parentID *string) error
	AttachCustomer(ctx context.Context, resellerID, userID string) error
	CreateCustomer(ctx context.Context, resellerID string, u *models.User) error
	SetCustomerSuspendedByReseller(ctx context.Context, userID string, suspended bool) error
	SetCustomerPackage(ctx context.Context, userID string, packageID *string) error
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
	// UnmakeReseller clears the reseller flag and deletes the reseller's own
	// packages in one transaction. It refuses with ErrResellerHasCustomers
	// while the account has customers and with *PackageInUseError while any
	// account is on one of its packages.
	UnmakeReseller(ctx context.Context, resellerID string) error
	// DeleteOwnedPackages deletes the reseller's own packages, with the same
	// refusals. Deleting a reseller account calls it before anything else:
	// the packages' owner foreign key is RESTRICT.
	DeleteOwnedPackages(ctx context.Context, resellerID string) error
}

// ErrResellerHasCustomers is returned by UnmakeReseller and
// DeleteOwnedPackages while the reseller still has customers.
var ErrResellerHasCustomers = errors.New("repository: reseller has customers")

func (r *resellerRepo) UnmakeReseller(ctx context.Context, resellerID string) error {
	return r.dropOwnedPackages(ctx, resellerID, true)
}

func (r *resellerRepo) DeleteOwnedPackages(ctx context.Context, resellerID string) error {
	return r.dropOwnedPackages(ctx, resellerID, false)
}

// dropOwnedPackages locks the reseller row first, then its packages (nothing
// locks the reseller row after a package row), so no customer or package can
// be added under it while it runs.
func (r *resellerRepo) dropOwnedPackages(ctx context.Context, resellerID string, unmake bool) error {
	if resellerID == "" {
		return ErrResellerIDRequired
	}
	return inLockRetryTx(ctx, r.db, func(tx *gorm.DB) error {
		var reseller models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&reseller, "id = ?", resellerID).Error; err != nil {
			return translate(err)
		}
		var ids []string
		if err := tx.Model(&models.HostingPackage{}).Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("owner_reseller_id = ?", resellerID).Order("id").Pluck("id", &ids).Error; err != nil {
			return err
		}
		// Backstop: with no customers the users trigger already makes a user
		// on one of these packages impossible. Counted by users.package_id,
		// not by customers.
		var users int64
		if len(ids) > 0 {
			if err := tx.Model(&models.User{}).Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("package_id IN ?", ids).Count(&users).Error; err != nil {
				return err
			}
		}
		// The first plain read comes after every lock (see retryLockConflict).
		var customers int64
		if err := tx.Model(&models.User{}).Where("parent_user_id = ?", resellerID).Count(&customers).Error; err != nil {
			return err
		}
		if customers > 0 {
			return ErrResellerHasCustomers
		}
		if users > 0 {
			return &PackageInUseError{Users: users}
		}
		if len(ids) > 0 {
			if err := tx.Where("id IN ?", ids).Delete(&models.HostingPackage{}).Error; err != nil {
				return translate(err)
			}
		}
		if !unmake {
			return nil
		}
		return translate(tx.Model(&models.User{}).Where("id = ?", resellerID).
			Updates(map[string]any{"is_reseller": false, "updated_at": time.Now().UTC()}).Error)
	})
}

func packageAllowedFor(tx *gorm.DB, resellerID, pkgID string) (bool, error) {
	var count int64
	if err := tx.Model(&models.ResellerPackage{}).Where("reseller_id = ? AND package_id = ?", resellerID, pkgID).Count(&count).Error; err != nil {
		return false, err
	}
	if count > 0 {
		return true, nil
	}
	if err := tx.Model(&models.HostingPackage{}).Where("id = ? AND owner_reseller_id = ?", pkgID, resellerID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// CreateCustomer locks the reseller while validating and inserting the
// allocated customer, so parallel creates cannot exceed quota.
func (r *resellerRepo) CreateCustomer(ctx context.Context, resellerID string, u *models.User) error {
	if resellerID == "" || u == nil {
		return ErrResellerIDRequired
	}
	return inLockRetryTx(ctx, r.db, func(tx *gorm.DB) error {
		var reseller models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&reseller, "id = ?", resellerID).Error; err != nil {
			return translate(err)
		}
		if !reseller.IsReseller || reseller.IsAdmin {
			return ErrResellerNotEligible
		}
		if reseller.Suspended {
			return ErrResellerSuspended
		}
		if u.IsAdmin {
			return ErrCustomerAdmin
		}
		if u.IsReseller {
			return ErrCustomerReseller
		}
		if u.PackageID == nil || *u.PackageID == "" {
			return ErrCustomerNeedsPackage
		}
		allowed, err := packageAllowedFor(tx, resellerID, *u.PackageID)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrPackageNotAllowed
		}
		if err := checkAllocation(tx, resellerID, *u.PackageID, ""); err != nil {
			return err
		}
		u.ParentUserID = &resellerID
		return translate(tx.Create(u).Error)
	})
}

func (r *resellerRepo) SetCustomerSuspendedByReseller(ctx context.Context, userID string, suspended bool) error {
	res := r.db.WithContext(ctx).Model(&models.User{}).Where("id = ?", userID).Updates(map[string]any{
		"suspended_by_reseller": suspended,
		"updated_at":            time.Now().UTC(),
	})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

type resellerRepo struct{ db *gorm.DB }

// NewResellerRepository returns a ResellerRepository backed by the given GORM handle.
func NewResellerRepository(db *gorm.DB) ResellerRepository { return &resellerRepo{db: db} }

func (r *resellerRepo) SetIsReseller(ctx context.Context, id string, enabled bool) error {
	res := r.db.WithContext(ctx).Model(&models.User{}).Where("id = ?", id).Updates(map[string]any{"is_reseller": enabled, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// SetParent changes an existing account's owner and, in the same transaction,
// revokes its API tokens: they carry no record of who minted them.
func (r *resellerRepo) SetParent(ctx context.Context, id string, parentID *string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		res := tx.Model(&models.User{}).Where("id = ?", id).Updates(map[string]any{"parent_user_id": parentID, "suspended_with_reseller": false, "suspended_by_reseller": false, "updated_at": now})
		if res.Error != nil {
			return translate(res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		if err := revokeAllTokensForUser(tx, id, now); err != nil {
			return fmt.Errorf("revoke API tokens of %s: %w", id, err)
		}
		return nil
	})
}

// AttachCustomer serializes quota allocation on the reseller row. Every
// check and the parent write share the transaction, so concurrent attaches
// cannot both consume the same remaining quota.
func (r *resellerRepo) AttachCustomer(ctx context.Context, resellerID, userID string) error {
	return inLockRetryTx(ctx, r.db, func(tx *gorm.DB) error {
		var reseller, customer models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&reseller, "id = ?", resellerID).Error; err != nil {
			return translate(err)
		}
		if !reseller.IsReseller || reseller.IsAdmin {
			return ErrResellerNotEligible
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, "id = ?", userID).Error; err != nil {
			return translate(err)
		}
		if resellerID == userID {
			return ErrCustomerSelf
		}
		if customer.IsAdmin {
			return ErrCustomerAdmin
		}
		if customer.IsReseller {
			return ErrCustomerReseller
		}
		if customer.ParentUserID != nil {
			if *customer.ParentUserID == resellerID {
				return nil
			}
			return ErrCustomerOtherParent
		}
		if customer.PackageID == nil || *customer.PackageID == "" {
			return ErrCustomerNeedsPackage
		}
		allowed, err := packageAllowedFor(tx, resellerID, *customer.PackageID)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrPackageNotAllowed
		}
		if err := checkAllocation(tx, resellerID, *customer.PackageID, ""); err != nil {
			return err
		}
		res := tx.Model(&models.User{}).Where("id = ?", userID).Updates(map[string]any{
			"parent_user_id":          resellerID,
			"suspended_with_reseller": false,
			"suspended_by_reseller":   false,
			"updated_at":              time.Now().UTC(),
		})
		if res.Error != nil {
			return translate(res.Error)
		}
		if res.RowsAffected != 1 {
			return ErrNotFound
		}
		if err := revokeAllTokensForUser(tx, userID, time.Now().UTC()); err != nil {
			return fmt.Errorf("revoke API tokens of %s: %w", userID, err)
		}
		return nil
	})
}

// SetCustomerPackage applies an allowed-package and allocated-total check
// while holding the same reseller lock used by AttachCustomer.
func (r *resellerRepo) SetCustomerPackage(ctx context.Context, userID string, packageID *string) error {
	return retryLockConflict(ctx, func() error {
		var customer models.User
		// Read outside the transaction: its first statement must be the reseller
		// lock, so the allocation check's plain reads see every committed row.
		if err := r.db.WithContext(ctx).First(&customer, "id = ?", userID).Error; err != nil {
			return translate(err)
		}
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			initialParent := customer.ParentUserID
			var reseller models.User
			if initialParent != nil {
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&reseller, "id = ?", *initialParent).Error; err != nil {
					return translate(err)
				}
			}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, "id = ?", userID).Error; err != nil {
				return translate(err)
			}
			if !sameParent(initialParent, customer.ParentUserID) {
				if customer.ParentUserID != nil {
					return ErrCustomerOtherParent
				}
				// The customer was detached while this request waited for the
				// reseller lock. Its package now belongs to the ordinary user
				// update path, but we already hold the row lock, so write it here.
				return updateCustomerPackage(tx, userID, packageID)
			}
			if customer.ParentUserID == nil {
				return updateCustomerPackage(tx, userID, packageID)
			}
			if customer.IsAdmin {
				return ErrCustomerAdmin
			}
			if customer.IsReseller {
				return ErrCustomerReseller
			}
			if !reseller.IsReseller || reseller.IsAdmin {
				return ErrResellerNotEligible
			}
			if packageID == nil || *packageID == "" {
				return ErrCustomerNeedsPackage
			}
			resellerID := *initialParent
			allowed, err := packageAllowedFor(tx, resellerID, *packageID)
			if err != nil {
				return err
			}
			if !allowed {
				return ErrPackageNotAllowed
			}
			old := ""
			if customer.PackageID != nil {
				old = *customer.PackageID
			}
			if err := checkAllocation(tx, resellerID, *packageID, userID); err != nil {
				return err
			}
			if old == *packageID {
				return nil
			}
			return updateCustomerPackage(tx, userID, packageID)
		})
	})
}

func sameParent(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func updateCustomerPackage(tx *gorm.DB, userID string, packageID *string) error {
	res := tx.Model(&models.User{}).Where("id = ?", userID).Updates(map[string]any{
		"package_id": packageID,
		"updated_at": time.Now().UTC(),
	})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected != 1 {
		return ErrNotFound
	}
	return nil
}

func checkAllocation(tx *gorm.DB, resellerID, newPackageID, excludedUserID string) error {
	var q models.ResellerQuota
	if err := tx.Where("reseller_id = ?", resellerID).Take(&q).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrQuotaAccounts
		}
		return err
	}
	var pkg models.HostingPackage
	if err := tx.First(&pkg, "id = ?", newPackageID).Error; err != nil {
		return translate(err)
	}
	if pkg.DiskQuotaMB == 0 || pkg.BandwidthQuotaMB == 0 {
		return ErrPackageUnlimited
	}
	accounts, disk, bandwidth, err := allocatedTotals(tx, resellerID, excludedUserID)
	if err != nil {
		return err
	}
	if uint64(accounts)+1 > uint64(q.MaxAccounts) {
		return ErrQuotaAccounts
	}
	if disk+uint64(pkg.DiskQuotaMB) > q.MaxDiskMB {
		return ErrQuotaDisk
	}
	if bandwidth+uint64(pkg.BandwidthQuotaMB) > q.MaxBandwidthMB {
		return ErrQuotaBandwidth
	}
	return nil
}

// allocatedTotals sums what the reseller's customers hold by their packages:
// the one rule every allocation check uses. excludedUserID leaves one
// customer out (the one being moved); "" leaves nobody out.
func allocatedTotals(tx *gorm.DB, resellerID, excludedUserID string) (accounts int64, disk, bandwidth uint64, err error) {
	var current struct {
		Accounts  int64
		Disk      uint64
		Bandwidth uint64
	}
	query := tx.Table("users AS c").Select("COUNT(*) AS accounts, COALESCE(SUM(p.disk_quota_mb),0) AS disk, COALESCE(SUM(p.bandwidth_quota_mb),0) AS bandwidth").Joins("JOIN hosting_packages AS p ON p.id = c.package_id").Where("c.parent_user_id = ? AND c.is_admin = 0 AND c.is_reseller = 0", resellerID)
	if excludedUserID != "" {
		query = query.Where("c.id <> ?", excludedUserID)
	}
	if err := query.Scan(&current).Error; err != nil {
		return 0, 0, 0, err
	}
	return current.Accounts, current.Disk, current.Bandwidth, nil
}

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
	ids := []string{}
	if resellerID == "" {
		return ids, nil
	}
	if err := r.db.WithContext(ctx).Model(&models.ResellerPackage{}).
		Where("reseller_id = ?", resellerID).
		Order("package_id").
		Pluck("package_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list reseller packages: %w", translate(err))
	}
	return ids, nil
}

type ErrBaseHasDerived struct{ Names []string }

func (e *ErrBaseHasDerived) Error() string {
	return "allowed base has derived reseller packages: " + strings.Join(e.Names, ", ")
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
		var reseller models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&reseller, "id = ?", resellerID).Error; err != nil {
			return translate(err)
		}
		var previous []string
		if err := tx.Model(&models.ResellerPackage{}).Where("reseller_id = ?", resellerID).Pluck("package_id", &previous).Error; err != nil {
			return err
		}
		var owned int64
		if len(ids) > 0 {
			if err := tx.Model(&models.HostingPackage{}).Where("id IN ? AND owner_reseller_id IS NOT NULL", ids).Count(&owned).Error; err != nil {
				return err
			}
		}
		if owned > 0 {
			return ErrPackageIsResellerOwned
		}
		keep := make(map[string]bool, len(ids))
		for _, id := range ids {
			keep[id] = true
		}
		removed := []string{}
		for _, id := range previous {
			if !keep[id] {
				removed = append(removed, id)
			}
		}
		if len(removed) > 0 {
			var names []string
			if err := tx.Model(&models.HostingPackage{}).Where("owner_reseller_id = ? AND base_package_id IN ?", resellerID, removed).Order("name").Pluck("name", &names).Error; err != nil {
				return err
			}
			if len(names) > 0 {
				return &ErrBaseHasDerived{Names: names}
			}
		}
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
	ids := []string{}
	if resellerID == "" {
		return ids, nil
	}
	if err := r.customersOf(ctx, resellerID).Order("c.id").Pluck("c.id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list reseller customers: %w", translate(err))
	}
	return ids, nil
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
