package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ResellerPackageStore is a reseller's access to its own packages. Every
// lookup is by (id, owner): another reseller's package, an admin package and
// an id that does not exist all give ErrNotFound.
//
// Lock order of every write: the reseller row FOR UPDATE, the base FOR SHARE,
// the reseller package FOR UPDATE, then the users on that package FOR UPDATE.
// The admin base update takes the base FOR UPDATE and then the derived
// packages, so the two cannot deadlock. Every lock is taken before the first
// plain SELECT of the transaction (see retryLockConflict).
type ResellerPackageStore interface {
	CreateResellerPackage(ctx context.Context, resellerID, baseID string, derive func(*models.HostingPackage, string) (*models.HostingPackage, error)) (*models.HostingPackage, error)
	// ListOwned returns the reseller's packages ordered by name.
	ListOwned(ctx context.Context, resellerID string) ([]OwnedPackage, error)
	GetOwned(ctx context.Context, resellerID, id string) (*OwnedPackage, error)
	// UpdateOwned applies edit under the locks and writes columns. It returns
	// the stored package and the columns that changed; no changed column
	// writes nothing. An edit that raises disk or bandwidth is refused with
	// ErrQuotaDisk / ErrQuotaBandwidth when the reseller's customers would
	// then hold more than its quota. A lowering edit is never refused by it.
	UpdateOwned(ctx context.Context, resellerID, id string, edit ResellerEditFunc, columns []string) (*models.HostingPackage, []string, error)
	// DeleteOwned deletes the package and returns it. It refuses with
	// *PackageInUseError while any account is on it.
	DeleteOwned(ctx context.Context, resellerID, id string) (*models.HostingPackage, error)
}

// OwnedPackage is a reseller package with its base's name and the number of accounts on it.
type OwnedPackage struct {
	Package   models.HostingPackage
	BaseName  string
	Customers int64
}

// ResellerEditFunc returns the edited package and the columns that changed
// (packageops.EditOwned). It is passed in because packageops imports this
// package.
type ResellerEditFunc func(base, current *models.HostingPackage) (*models.HostingPackage, []string, error)

func NewResellerPackageStore(db *gorm.DB) ResellerPackageStore { return &packageRepo{db: db} }

func (r *packageRepo) ListOwned(ctx context.Context, resellerID string) ([]OwnedPackage, error) {
	out, err := r.owned(ctx, resellerID, "")
	if err != nil {
		return nil, fmt.Errorf("list reseller packages: %w", err)
	}
	return out, nil
}

func (r *packageRepo) GetOwned(ctx context.Context, resellerID, id string) (*OwnedPackage, error) {
	if id == "" {
		return nil, ErrNotFound
	}
	out, err := r.owned(ctx, resellerID, id)
	if err != nil {
		return nil, fmt.Errorf("get reseller package: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return &out[0], nil
}

// owned loads the reseller's packages (one of them when id is set) with the
// base names and the account counts: three queries, whatever the row count.
func (r *packageRepo) owned(ctx context.Context, resellerID, id string) ([]OwnedPackage, error) {
	out := []OwnedPackage{}
	if resellerID == "" {
		return out, nil
	}
	db := r.db.WithContext(ctx)
	var pkgs []models.HostingPackage
	q := db.Where("owner_reseller_id = ?", resellerID)
	if id != "" {
		q = q.Where("id = ?", id)
	}
	if err := q.Order("name").Find(&pkgs).Error; err != nil {
		return nil, translate(err)
	}
	if len(pkgs) == 0 {
		return out, nil
	}
	ids := make([]string, len(pkgs))
	for i := range pkgs {
		ids[i] = pkgs[i].ID
	}
	var bases []struct{ ID, BaseName string }
	if err := db.Table("hosting_packages AS p").Select("p.id AS id, b.name AS base_name").
		Joins("JOIN hosting_packages AS b ON b.id = p.base_package_id").
		Where("p.id IN ? AND p.owner_reseller_id = ?", ids, resellerID).Scan(&bases).Error; err != nil {
		return nil, translate(err)
	}
	var counts []struct {
		PackageID string
		Customers int64
	}
	if err := db.Model(&models.User{}).Select("package_id, COUNT(*) AS customers").
		Where("package_id IN ?", ids).Group("package_id").Scan(&counts).Error; err != nil {
		return nil, translate(err)
	}
	baseName := make(map[string]string, len(bases))
	for _, b := range bases {
		baseName[b.ID] = b.BaseName
	}
	customers := make(map[string]int64, len(counts))
	for _, c := range counts {
		customers[c.PackageID] = c.Customers
	}
	for i := range pkgs {
		out = append(out, OwnedPackage{Package: pkgs[i], BaseName: baseName[pkgs[i].ID], Customers: customers[pkgs[i].ID]})
	}
	return out, nil
}

// ownedBaseID finds the base of the reseller's package, to know which row to
// lock. It runs before the transaction: base_package_id never changes (a
// trigger refuses it), and a plain read inside would fix the read view
// before the locks.
func (r *packageRepo) ownedBaseID(ctx context.Context, resellerID, id string) (string, error) {
	if resellerID == "" || id == "" {
		return "", ErrNotFound
	}
	var p models.HostingPackage
	if err := r.db.WithContext(ctx).Select("id", "base_package_id").
		Where("id = ? AND owner_reseller_id = ?", id, resellerID).Take(&p).Error; err != nil {
		return "", translate(err)
	}
	if p.BasePackageID == nil || *p.BasePackageID == "" {
		return "", ErrNotFound
	}
	return *p.BasePackageID, nil
}

// lockOwned takes the write locks in order: reseller, base, package.
func lockOwned(tx *gorm.DB, resellerID, id, baseID string) (base, current *models.HostingPackage, err error) {
	var reseller models.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&reseller, "id = ?", resellerID).Error; err != nil {
		return nil, nil, translate(err)
	}
	if !reseller.IsReseller || reseller.IsAdmin {
		return nil, nil, ErrResellerNotEligible
	}
	if reseller.Suspended {
		return nil, nil, ErrResellerSuspended
	}
	base, current = &models.HostingPackage{}, &models.HostingPackage{}
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(base, "id = ?", baseID).Error; err != nil {
		return nil, nil, translate(err)
	}
	// Deleted while this request waited for the locks: ErrNotFound.
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		First(current, "id = ? AND owner_reseller_id = ? AND base_package_id = ?", id, resellerID, baseID).Error; err != nil {
		return nil, nil, translate(err)
	}
	return base, current, nil
}

func (r *packageRepo) UpdateOwned(ctx context.Context, resellerID, id string, edit ResellerEditFunc, columns []string) (*models.HostingPackage, []string, error) {
	if edit == nil || len(columns) == 0 {
		return nil, nil, errors.New("update reseller package: an edit function and its columns are required")
	}
	var (
		out  *models.HostingPackage
		cols []string
	)
	err := retryLockConflict(ctx, func() error {
		out, cols = nil, nil // nothing from a run that is retried
		baseID, err := r.ownedBaseID(ctx, resellerID, id)
		if err != nil {
			return err
		}
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			base, current, err := lockOwned(tx, resellerID, id, baseID)
			if err != nil {
				return err
			}
			edited, changed, err := edit(base, current)
			if err != nil {
				return err
			}
			if len(changed) == 0 {
				out = current
				return nil
			}
			raisedDisk := edited.DiskQuotaMB > current.DiskQuotaMB
			raisedBandwidth := edited.BandwidthQuotaMB > current.BandwidthQuotaMB
			if raisedDisk || raisedBandwidth {
				// No account joins or leaves the package between the write
				// and the totals below.
				var onPackage []string
				if err := tx.Model(&models.User{}).Clauses(clause.Locking{Strength: "UPDATE"}).
					Where("package_id = ?", id).Pluck("id", &onPackage).Error; err != nil {
					return translate(err)
				}
			}
			edited.UpdatedAt = time.Now().UTC()
			// An explicit column list: Updates(struct) alone skips zero values,
			// so "SSH off" or "FTP 0" would silently change nothing.
			if err := tx.Model(&models.HostingPackage{}).Where("id = ?", id).Select(columns).Updates(edited).Error; err != nil {
				return translate(err)
			}
			if raisedDisk || raisedBandwidth {
				// Checked after the write, with the new values in the sums.
				// Returning an error rolls the write back.
				var q models.ResellerQuota
				if err := tx.Where("reseller_id = ?", resellerID).Take(&q).Error; err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return ErrQuotaDisk
					}
					return translate(err)
				}
				_, disk, bandwidth, err := allocatedTotals(tx, resellerID, "")
				if err != nil {
					return translate(err)
				}
				if raisedDisk && disk > q.MaxDiskMB {
					return ErrQuotaDisk
				}
				if raisedBandwidth && bandwidth > q.MaxBandwidthMB {
					return ErrQuotaBandwidth
				}
			}
			out, cols = edited, changed
			return nil
		})
	})
	if err != nil {
		return nil, nil, fmt.Errorf("update reseller package: %w", err)
	}
	return out, cols, nil
}

func (r *packageRepo) DeleteOwned(ctx context.Context, resellerID, id string) (*models.HostingPackage, error) {
	var deleted *models.HostingPackage
	err := retryLockConflict(ctx, func() error {
		deleted = nil
		baseID, err := r.ownedBaseID(ctx, resellerID, id)
		if err != nil {
			return err
		}
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			_, current, err := lockOwned(tx, resellerID, id, baseID)
			if err != nil {
				return err
			}
			var users int64
			// FOR UPDATE locks the users' package_id index range until commit,
			// so no account is put on the package between the count and the delete.
			if err := tx.Model(&models.User{}).Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("package_id = ?", id).Count(&users).Error; err != nil {
				return translate(err)
			}
			if users > 0 {
				return &PackageInUseError{Users: users}
			}
			// A reseller package is never the server's default package, so
			// nothing else names it.
			if err := tx.Delete(&models.HostingPackage{}, "id = ? AND owner_reseller_id = ?", id, resellerID).Error; err != nil {
				return translate(err)
			}
			deleted = current
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("delete reseller package: %w", err)
	}
	return deleted, nil
}
