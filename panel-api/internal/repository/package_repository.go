package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// PackageRepository defines data access for hosting packages.
type PackageRepository interface {
	Create(ctx context.Context, p *models.HostingPackage) error
	FindByID(ctx context.Context, id string) (*models.HostingPackage, error)
	FindByName(ctx context.Context, name string) (*models.HostingPackage, error)
	// List returns every package, reseller-owned ones included: the server-wide
	// sweeps (webmail, website mail, SSH, PHP) must reach users on them.
	List(ctx context.Context, opts ListOptions) ([]models.HostingPackage, int64, error)
	// ListAdmin returns admin packages only (owner_reseller_id IS NULL). Every
	// admin list and picker uses it.
	ListAdmin(ctx context.Context, opts ListOptions) ([]models.HostingPackage, int64, error)
	// Update is UpdateWithResync without a resync function: it fails with
	// ErrResyncRequired when the package has derived reseller packages.
	Update(ctx context.Context, p *models.HostingPackage) error
	// UpdateWithResync writes an admin package and, in the same transaction,
	// re-syncs every reseller package derived from it. It returns the derived
	// packages that changed. A reseller-owned p gives ErrResellerPackage.
	UpdateWithResync(ctx context.Context, p *models.HostingPackage, resync PackageResyncFunc, derivedColumns []string) ([]DerivedChange, error)
	Delete(ctx context.Context, id string) error

	// EnsureDefaults seeds the three default Tier 1/2/3 packages on a
	// fresh install (GH #231). No-op once any package row exists, so it
	// never fights an operator who renamed or deleted the defaults.
	EnsureDefaults(ctx context.Context) error
}

// ResellerPackageCreator exposes the reseller create transaction separately
// from PackageRepository so existing package readers and fakes stay narrow.
type ResellerPackageCreator interface {
	CreateResellerPackage(ctx context.Context, resellerID, baseID string, derive func(*models.HostingPackage, string) (*models.HostingPackage, error)) (*models.HostingPackage, error)
}

type packageRepo struct{ db *gorm.DB }

func NewPackageRepository(db *gorm.DB) PackageRepository {
	return &packageRepo{db: db}
}

func (r *packageRepo) Create(ctx context.Context, p *models.HostingPackage) error {
	if err := r.db.WithContext(ctx).Create(p).Error; err != nil {
		return translate(err)
	}
	return nil
}

func (r *packageRepo) FindByID(ctx context.Context, id string) (*models.HostingPackage, error) {
	var p models.HostingPackage
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&p).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

// FindByName matches admin packages only: a reseller package may share an
// admin package's name, and every caller is an admin name lookup.
func (r *packageRepo) FindByName(ctx context.Context, name string) (*models.HostingPackage, error) {
	var p models.HostingPackage
	if err := r.db.WithContext(ctx).Where("name = ? AND owner_reseller_id IS NULL", name).First(&p).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

// packageListCols — packages only have a meaningful name field for
// search. Sort allows name/created_at. Historical default was name ASC.
var packageListCols = ListCols{
	Search: []string{"name"},
	Sort: []string{
		"name", "disk_quota_mb", "bandwidth_quota_mb", "max_domains",
		"max_email_accounts", "max_databases", "ssh_enabled", "php_exec_enabled",
		"created_at",
	},
	DefaultSort: "name",
}

func (r *packageRepo) List(ctx context.Context, opts ListOptions) ([]models.HostingPackage, int64, error) {
	return r.list(r.db.WithContext(ctx).Model(&models.HostingPackage{}), opts)
}

func (r *packageRepo) ListAdmin(ctx context.Context, opts ListOptions) ([]models.HostingPackage, int64, error) {
	return r.list(r.db.WithContext(ctx).Model(&models.HostingPackage{}).Where("owner_reseller_id IS NULL"), opts)
}

func (r *packageRepo) list(base *gorm.DB, opts ListOptions) ([]models.HostingPackage, int64, error) {
	var (
		pkgs  []models.HostingPackage
		total int64
	)

	countQ := applyListOptions(base.Session(&gorm.Session{}), ListOptions{Search: opts.Search}, packageListCols)
	if err := countQ.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	// When caller didn't ask for a sort direction, preserve the historical
	// alphabetical-ASC default rather than applying the generic DESC.
	if opts.Sort == "" && opts.Order == "" {
		opts.Order = "asc"
	}
	q := applyListOptions(base.Session(&gorm.Session{}), opts, packageListCols)
	if err := q.Find(&pkgs).Error; err != nil {
		return nil, 0, err
	}
	return pkgs, total, nil
}

// ErrResellerPackage is returned when an admin write (Update, Delete) targets a
// reseller-owned package. Reseller packages have their own write path.
var ErrResellerPackage = errors.New("repository: package is owned by a reseller")

// ErrResyncRequired is returned when a package with derived reseller packages
// is updated without a resync function: the derived packages would drift.
var ErrResyncRequired = errors.New("repository: package has derived reseller packages; update it with a resync function")

// PackageResyncFunc returns derived re-synced to base and the columns that
// changed (packageops.Resync). It is passed in because packageops imports
// this package.
type PackageResyncFunc func(base, derived *models.HostingPackage) (*models.HostingPackage, []string)

// DerivedChange is one reseller package an admin update of its base changed.
type DerivedChange struct {
	ID      string
	Name    string
	Columns []string
}

func (r *packageRepo) Update(ctx context.Context, p *models.HostingPackage) error {
	_, err := r.UpdateWithResync(ctx, p, nil, nil)
	return err
}

// UpdateWithResync locks the base, then its derived packages (the order every
// path uses: base FOR UPDATE, then derived FOR UPDATE), so a concurrent
// reseller create or edit, which holds the base FOR SHARE, waits for the new
// base values.
func (r *packageRepo) UpdateWithResync(ctx context.Context, p *models.HostingPackage, resync PackageResyncFunc, derivedColumns []string) ([]DerivedChange, error) {
	var changes []DerivedChange
	err := inLockRetryTx(ctx, r.db, func(tx *gorm.DB) error {
		changes = nil // nothing from a run that is retried
		var locked models.HostingPackage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, "id = ?", p.ID).Error; err != nil {
			return translate(err)
		}
		if locked.OwnerResellerID != nil {
			return ErrResellerPackage
		}
		// Allowlist MUST list every column the API update handler can set, or that
		// field silently never persists (GH #170 docker_app_slugs + #402
		// php_exec_enabled + the M18 resource limits were all dropped this way).
		// See feedback_domain_update_allowlist_silent_drop.
		if err := tx.Model(p).Where("id = ?", p.ID).Select(
			"name", "disk_quota_mb", "bandwidth_quota_mb", "max_domains",
			"max_email_accounts", "max_databases", "max_database_users",
			"cpu_quota_percent", "memory_limit_mb", "io_read_mbps", "io_write_mbps",
			"max_tasks", "max_docker_apps", "max_python_apps", "max_background_workers", "max_ftp_accounts", "docker_app_slugs",
			"ssh_enabled", "cgi_enabled", "php_exec_enabled",
			// GH #1798: per-package egress allowances — must be listed or the admin's
			// SSH-out / ICMP toggles save-with-success and revert on reload
			// (the same allowlist silent-drop scar).
			"egress_ssh_out", "egress_ssh_out_cidrs", "egress_icmp",
			// GH #1628: webmail package entitlement — must be listed or the admin's
			// webmail toggle saves-with-success and reverts on reload.
			"webmail_enabled",
			// GH #2056: "Website sends email" entitlement — same silent-drop scar.
			"website_sends_email",
			// GH #2276: Composer entitlement — same silent-drop scar.
			"composer_enabled",
			// GH #2277: Git deploy entitlement — same silent-drop scar.
			"git_deploy_enabled",
			// GH #2502: webmail branding entitlement — same silent-drop scar.
			"webmail_branding_enabled",
			// GH #2165: Redis keys per call — same silent-drop scar.
			"redis_keys_per_call",
			// GH #339: FPM performance-policy columns were missing from the Select
			// allowlist, so GORM silently dropped them on update and the policy never
			// persisted (the "allowlist silent drop" scar again).
			"fpm_max_children_cap", "fpm_worker_mem_mb", "fpm_user_can_edit",
			"fpm_advanced_mode", "fpm_version_defaults",
			// GH #2680: admin per-package site cap. Same silent-drop scar otherwise.
			"fpm_site_max_children",
			"nspawn_image_version",
			// GH #454: tenant backup entitlement columns. Added to the model + API
			// update handler but missed here, so the admin's backup-limit changes
			// reported success yet silently never persisted (reverted on reload) —
			// the allowlist silent-drop scar exactly as warned above.
			// GH #454 7B: max_backup_schedules was added later than the other four
			// and missed here too — editing "Max Backup Schedules" on a package
			// reported success but reverted on reload (same silent-drop scar).
			"max_backups", "max_backup_schedules", "scheduled_backups_enabled",
			"allowed_backup_destination_kinds", "backup_retention_policy",
			// GH #2907: tenant destination kinds (same silent-drop scar otherwise).
			"tenant_backup_destination_kinds",
			// GH #1701: per-package PHP settings policy.
			"php_settings_policy",
			// GH #1701: per-package disabled PHP functions (php_exec_enabled above
			// is written with it, derived from the list).
			"php_disabled_functions",
			"updated_at",
		).Updates(p).Error; err != nil {
			return translate(err)
		}
		var derived []models.HostingPackage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("base_package_id = ?", p.ID).Order("id").Find(&derived).Error; err != nil {
			return err
		}
		if len(derived) == 0 {
			return nil
		}
		if resync == nil || len(derivedColumns) == 0 {
			return ErrResyncRequired
		}
		// Re-sync from the row as stored, not from the caller's struct.
		var base models.HostingPackage
		if err := tx.First(&base, "id = ?", p.ID).Error; err != nil {
			return translate(err)
		}
		now := time.Now().UTC()
		for i := range derived {
			out, cols := resync(&base, &derived[i])
			if len(cols) == 0 {
				continue
			}
			out.UpdatedAt = now
			// An explicit column list: Updates(struct) alone skips zero values,
			// so "SSH off" or "FTP 0" would silently change nothing.
			if err := tx.Model(&models.HostingPackage{}).Where("id = ?", derived[i].ID).Select(derivedColumns).Updates(out).Error; err != nil {
				return translate(err)
			}
			changes = append(changes, DerivedChange{ID: derived[i].ID, Name: derived[i].Name, Columns: cols})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// ErrResellerPackageLimit is returned when a reseller already owns 20 packages.
var ErrResellerPackageLimit = errors.New("repository: reseller package limit reached")
var ErrBaseNotAllowed = errors.New("repository: base package is not allowed by reseller")

type PackageHasDerivedError struct{ Names []string }

func (e *PackageHasDerivedError) Error() string {
	return fmt.Sprintf("package has reseller packages derived from it: %s", strings.Join(e.Names, ", "))
}
func (e *PackageHasDerivedError) Is(target error) bool { return target == ErrConflict }

func (r *packageRepo) CreateResellerPackage(ctx context.Context, resellerID, baseID string, derive func(*models.HostingPackage, string) (*models.HostingPackage, error)) (*models.HostingPackage, error) {
	var created *models.HostingPackage
	err := inLockRetryTx(ctx, r.db, func(tx *gorm.DB) error {
		created = nil
		var reseller models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&reseller, "id = ?", resellerID).Error; err != nil {
			return translate(err)
		}
		if !reseller.IsReseller || reseller.IsAdmin {
			return ErrResellerNotEligible
		}
		// The handler checks too, but an admin can suspend the reseller
		// while the request is in flight.
		if reseller.Suspended {
			return ErrResellerSuspended
		}
		var base models.HostingPackage
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&base, "id = ?", baseID).Error; err != nil {
			return translate(err)
		}
		if base.OwnerResellerID != nil {
			return ErrBaseNotAdminPackage
		}
		var allowed int64
		if err := tx.Model(&models.ResellerPackage{}).Where("reseller_id = ? AND package_id = ?", resellerID, baseID).Count(&allowed).Error; err != nil {
			return err
		}
		if allowed == 0 {
			return ErrBaseNotAllowed
		}
		var count int64
		if err := tx.Model(&models.HostingPackage{}).Where("owner_reseller_id = ?", resellerID).Count(&count).Error; err != nil {
			return err
		}
		if count >= 20 {
			return ErrResellerPackageLimit
		}
		p, err := derive(&base, resellerID)
		if err != nil {
			return err
		}
		// No defaults here: a derived package copies its base, zeros included.
		// HostingPackage has no associations; Select("*") would save them if one is added.
		if err := tx.Select("*").Create(p).Error; err != nil {
			return translate(err)
		}
		created = p
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("create reseller package: %w", err)
	}
	return created, nil
}

// PackageInUseError: users are still on the package. users.package_id has no
// foreign key, so Delete checks; a deleted package would leave them on an id
// that no longer loads, and package-limited creates refuse on that.
type PackageInUseError struct{ Users int64 }

func (e *PackageInUseError) Error() string {
	return fmt.Sprintf("%d user(s) are on this package; move them to another package first", e.Users)
}

func (e *PackageInUseError) Is(target error) bool { return target == ErrConflict }

// Delete removes the package and, in the same transaction, clears the server's
// default package for migrations when it was this one, so the setting never
// names a package that is gone. It refuses while any user is on the package.
func (r *packageRepo) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var pkg models.HostingPackage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&pkg, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return err
		}
		if pkg.OwnerResellerID != nil {
			return ErrResellerPackage
		}
		var users int64
		// FOR UPDATE locks the users' package_id index range until commit, so
		// no user can be put on the package between this count and the delete.
		if err := tx.Model(&models.User{}).Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("package_id = ?", id).Count(&users).Error; err != nil {
			return err
		}
		if users > 0 {
			return &PackageInUseError{Users: users}
		}
		var names []string
		if err := tx.Model(&models.HostingPackage{}).Where("base_package_id = ?", id).Order("name").Pluck("name", &names).Error; err != nil {
			return err
		}
		if len(names) > 0 {
			return &PackageHasDerivedError{Names: names}
		}
		res := tx.Delete(&models.HostingPackage{}, "id = ?", id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return tx.Model(&models.ServerSettings{}).Where("default_package_id = ?", id).
			Update("default_package_id", nil).Error
	})
}

// defaultPackages are the Tier 1/2/3 starter plans seeded on first boot
// (GH #231). Values are deliberately modest, cPanel-style tiers; operators
// edit or delete them from the admin Packages page. Zero = unlimited per
// the model contract, so every limit here is an explicit non-zero cap.
func defaultPackages(now time.Time) []models.HostingPackage {
	mk := func(name string, diskMB, bwMB, cpu, memMB, tasks, domains, email, dbs, dbUsers, dockerApps uint32, ssh bool) models.HostingPackage {
		p := models.HostingPackage{
			ID:               ids.NewULID(),
			Name:             name,
			DiskQuotaMB:      diskMB,
			BandwidthQuotaMB: bwMB,
			CPUQuotaPercent:  cpu,
			MemoryLimitMB:    memMB,
			MaxTasks:         tasks,
			MaxDomains:       domains,
			MaxEmailAccounts: email,
			MaxDatabases:     dbs,
			MaxDatabaseUsers: dbUsers,
			MaxDockerApps:    dockerApps,
			SSHEnabled:       ssh,
			// GH #1628: seeded default packages ship with webmail ON (a plain
			// bool can't fall back to the column DEFAULT, so set it explicitly).
			WebmailEnabled: true,
			// GH #2056: the starter plans keep PHP mail() working on a fresh
			// install, as every existing package does after migration 000317.
			WebsiteSendsEmail: true,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		models.ApplyNewPackageDefaults(&p, models.PackageFieldsSet{})
		return p
	}
	return []models.HostingPackage{
		//      name        disk    bw      cpu  mem   tasks dom email db dbu docker ssh
		mk("Tier 1", 5_000, 50_000, 50, 512, 100, 1, 5, 1, 1, 0, false),
		mk("Tier 2", 20_000, 200_000, 100, 1024, 200, 5, 25, 5, 5, 1, false),
		mk("Tier 3", 50_000, 500_000, 200, 2048, 400, 25, 100, 25, 25, 3, true),
	}
}

func (r *packageRepo) EnsureDefaults(ctx context.Context) error {
	var count int64
	if err := r.db.WithContext(ctx).Model(&models.HostingPackage{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil // already populated — never re-seed
	}
	defaults := defaultPackages(time.Now().UTC())
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i := range defaults {
			if err := tx.Create(&defaults[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
