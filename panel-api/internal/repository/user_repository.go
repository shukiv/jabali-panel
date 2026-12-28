package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// UserRepository is the interface handlers + services depend on. A *gorm.DB
// backed implementation is returned by NewUserRepository; tests can provide
// their own mock that satisfies this surface.
type UserRepository interface {
	Create(ctx context.Context, u *models.User) error
	FindByID(ctx context.Context, id string) (*models.User, error)
	FindByEmail(ctx context.Context, email string) (*models.User, error)
	// FindAllByEmail returns up to limit rows holding the address (ordered by
	// id). The column is not unique, so callers that act on one account use
	// it to tell a single match from an ambiguous one.
	FindAllByEmail(ctx context.Context, email string, limit int) ([]models.User, error)
	FindByUsername(ctx context.Context, username string) (*models.User, error)
	// FindByIDs returns the users matching the given ID set, in arbitrary
	// order. Used by list endpoints that need to denormalize user.username
	// onto sibling rows (e.g. admin Domains/Mailboxes columns) without a
	// per-row N+1.
	FindByIDs(ctx context.Context, ids []string) ([]models.User, error)
	// FindByKratosIdentityID looks up a panel user by their Kratos identity
	// UUID. Used by the Kratos middleware to resolve the session's identity
	// to the panel's own user.id (ULID), which is what ownership checks key
	// off throughout the API. Returns ErrNotFound for identities not yet
	// migrated — middleware treats that as unauthenticated.
	FindByKratosIdentityID(ctx context.Context, kratosID string) (*models.User, error)
	List(ctx context.Context, opts ListOptions) ([]models.User, int64, error)
	// Update writes only the profile columns (email, name_first, name_last).
	// The plan, UID and password hash have their own single-column writers
	// below, so a stale in-memory row can never put old values back.
	Update(ctx context.Context, u *models.User) error
	// SetPasswordHash writes password_hash alone. ErrNotFound if no row.
	SetPasswordHash(ctx context.Context, id, hash string) error
	// SetLinuxUID writes linux_uid alone (nil clears it). ErrNotFound if no row.
	SetLinuxUID(ctx context.Context, id string, uid *uint32) error
	// SetPackageID writes package_id alone (nil clears it). ErrNotFound if no
	// row; the users trigger's package-owner refusal maps to
	// ErrPackageOwnerMismatch.
	SetPackageID(ctx context.Context, id string, packageID *string) error
	// UpdateCLIPHPVersion sets the per-user CLI default PHP version (GH #256).
	// Dedicated method: the Select-allowlist Update would silently drop it, and
	// a *string lets NULL (auto) be written.
	UpdateCLIPHPVersion(ctx context.Context, id string, version *string) error
	// UpdateComposerChannel sets the per-user Composer version channel (GH #1332
	// item 13). Dedicated method — Update()'s Select allowlist would drop it.
	UpdateComposerChannel(ctx context.Context, id string, channel *string) error
	// UpdateUsername renames the tenant's login/Linux username (GH #1238).
	// Dedicated method: the Select-allowlist Update excludes username, so a
	// full-model Update would silently drop the rename.
	UpdateUsername(ctx context.Context, id string, username string) error
	// UpdateShadowDBUsernames repoints the mysqladmin/pgadmin shadow-role names
	// after a rename (GH #1238). A nil arg leaves that column untouched.
	UpdateShadowDBUsernames(ctx context.Context, id string, mysqladmin, pgadmin *string) error
	// LinkKratosIdentity writes kratos_identity_id on the row. Deliberately
	// separate from Update — Update's column allowlist excludes this field so
	// a profile-edit handler can't accidentally overwrite it, but the M20
	// compensating-transaction flow in BootstrapAdmin + POST /users + the CLI
	// create path all need to stamp it after the Kratos side succeeds.
	LinkKratosIdentity(ctx context.Context, userID, kratosID string) error
	// SetAdmin flips is_admin on the row. Deliberately separate from Update
	// so the profile-edit path can't accidentally escalate privileges.
	SetAdmin(ctx context.Context, id string, isAdmin bool) error
	// CountAdmins returns the number of non-deleted admin rows. Used to
	// refuse demoting / deleting the last admin and causing a lockout.
	CountAdmins(ctx context.Context) (int64, error)
	// FindAdminsByEmail returns all admin users. Panel-internal admin
	// lookups (e.g., to send them a system alert).
	FindAdminsByEmail(ctx context.Context) ([]*models.User, error)
	// SetSuspended flips users.suspended + stamps suspended_at +
	// suspend_reason. Kept separate from Update so the profile-edit
	// path can't accidentally lift / apply a suspension.
	SetSuspended(ctx context.Context, id string, suspended bool, reason string) error
	// SetSSHForwardingEnabled flips users.ssh_forwarding_enabled (GH #1229).
	// Dedicated method: the profile-edit path must not toggle a security
	// control, and the Select-allowlist Update would silently drop the column.
	SetSSHForwardingEnabled(ctx context.Context, id string, enabled bool) error
	Delete(ctx context.Context, id string) error
}

type userRepo struct{ db *gorm.DB }

// NewUserRepository returns a UserRepository backed by the given GORM handle.
func NewUserRepository(db *gorm.DB) UserRepository { return &userRepo{db: db} }

func (r *userRepo) Create(ctx context.Context, u *models.User) error {
	if err := r.db.WithContext(ctx).Create(u).Error; err != nil {
		return translate(err)
	}
	return nil
}

func (r *userRepo) FindByID(ctx context.Context, id string) (*models.User, error) {
	var u models.User
	if err := r.db.WithContext(ctx).First(&u, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}
	return &u, nil
}

func (r *userRepo) FindByEmail(ctx context.Context, email string) (*models.User, error) {
	var u models.User
	if err := r.db.WithContext(ctx).First(&u, "email = ?", email).Error; err != nil {
		return nil, translate(err)
	}
	return &u, nil
}

func (r *userRepo) FindAllByEmail(ctx context.Context, email string, limit int) ([]models.User, error) {
	var rows []models.User
	if err := r.db.WithContext(ctx).Where("email = ?", email).Order("id").Limit(limit).Find(&rows).Error; err != nil {
		return nil, translate(err)
	}
	return rows, nil
}

func (r *userRepo) FindByUsername(ctx context.Context, username string) (*models.User, error) {
	var u models.User
	if err := r.db.WithContext(ctx).First(&u, "username = ?", username).Error; err != nil {
		return nil, translate(err)
	}
	return &u, nil
}

func (r *userRepo) FindByIDs(ctx context.Context, ids []string) ([]models.User, error) {
	if len(ids) == 0 {
		return []models.User{}, nil
	}
	var out []models.User
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&out).Error; err != nil {
		return nil, translate(err)
	}
	return out, nil
}

func (r *userRepo) FindByKratosIdentityID(ctx context.Context, kratosID string) (*models.User, error) {
	if kratosID == "" {
		return nil, repoErrNotFound()
	}
	var u models.User
	if err := r.db.WithContext(ctx).First(&u, "kratos_identity_id = ?", kratosID).Error; err != nil {
		return nil, translate(err)
	}
	return &u, nil
}

// repoErrNotFound returns ErrNotFound as a sentinel for empty-key short-circuits.
// Kept as a function (not a constant ref) because translate() drives the normal
// path; this preserves the same "err is ErrNotFound" contract without round-
// tripping through GORM for an obviously empty lookup.
func repoErrNotFound() error { return ErrNotFound }

// userListCols — columns the API may search and sort by. password_hash
// is deliberately absent; email/name/username are the obvious admin-search
// targets. Sort allows flipping between recency and alphabetical.
var userListCols = ListCols{
	Search: []string{"email", "username", "name_first", "name_last"},
	// disk_used_kb is sortable because the sweeper persists it on the row
	// (migration 000257). A value that only exists behind a per-row API call
	// cannot appear here — the whitelist is checked against real columns.
	Sort:        []string{"email", "username", "name_first", "package_id", "created_at", "is_admin", "disk_used_kb"},
	DefaultSort: "created_at",
}

func (r *userRepo) List(ctx context.Context, opts ListOptions) ([]models.User, int64, error) {
	var (
		out   []models.User
		total int64
	)
	base := r.db.WithContext(ctx).Model(&models.User{})
	if opts.IsAdmin != nil {
		base = base.Where("is_admin = ?", *opts.IsAdmin)
	}
	if opts.Suspended != nil {
		base = base.Where("suspended = ?", *opts.Suspended)
	}

	// Count honours the search filter (so paginated total stays correct for
	// a filtered set) but ignores sort/offset/limit — those apply to the
	// fetch, not the cardinality. The is_admin filter is already baked into
	// `base` above so both count + fetch see it.
	countQ := applyListOptions(base.Session(&gorm.Session{}), ListOptions{Search: opts.Search}, userListCols)
	if err := countQ.Count(&total).Error; err != nil {
		return nil, 0, translate(err)
	}

	q := applyListOptions(base.Session(&gorm.Session{}), opts, userListCols)
	if err := q.Find(&out).Error; err != nil {
		return nil, 0, translate(err)
	}
	return out, total, nil
}

// UpdateUsername renames the tenant's username in isolation (GH #1238). Returns
// a translated duplicate-key error if the new username is already taken (the
// ux_users_username unique index), so the caller can surface a clean conflict.
func (r *userRepo) UpdateUsername(ctx context.Context, id string, username string) error {
	return translate(r.db.WithContext(ctx).
		Model(&models.User{}).
		Where("id = ?", id).
		Update("username", username).Error)
}

func (r *userRepo) UpdateShadowDBUsernames(ctx context.Context, id string, mysqladmin, pgadmin *string) error {
	updates := map[string]interface{}{}
	if mysqladmin != nil {
		updates["mysqladmin_username"] = *mysqladmin
	}
	if pgadmin != nil {
		updates["pgadmin_username"] = *pgadmin
	}
	if len(updates) == 0 {
		return nil
	}
	return translate(r.db.WithContext(ctx).
		Model(&models.User{}).Where("id = ?", id).Updates(updates).Error)
}

func (r *userRepo) UpdateCLIPHPVersion(ctx context.Context, id string, version *string) error {
	return translate(r.db.WithContext(ctx).Model(&models.User{}).
		Where("id = ?", id).Update("cli_php_version", version).Error)
}

func (r *userRepo) UpdateComposerChannel(ctx context.Context, id string, channel *string) error {
	return translate(r.db.WithContext(ctx).Model(&models.User{}).
		Where("id = ?", id).Update("composer_channel", channel).Error)
}

// UpdateDiskUsage writes the sweeper's snapshot. Dedicated method for the
// same reason UpdateCLIPHPVersion is one: Update() carries a Select
// allowlist, so these columns would be silently dropped by it.
//
// Deliberately does NOT touch updated_at — a background measurement is not
// a change to the account, and bumping it would make every user row look
// freshly edited every sweep.
func (r *userRepo) UpdateDiskUsage(ctx context.Context, id string, usedKB, limitKB uint64, checkedAt time.Time) error {
	return translate(r.db.WithContext(ctx).Model(&models.User{}).
		Where("id = ?", id).
		UpdateColumns(map[string]any{
			"disk_used_kb":    usedKB,
			"disk_limit_kb":   limitKB,
			"disk_checked_at": checkedAt,
		}).Error)
}

// DiskUsageRow is one account's measured usage for BatchUpdateDiskUsage.
type DiskUsageRow struct {
	UserID  string
	UsedKB  uint64
	LimitKB uint64
}

// diskUsageBatchChunk caps rows per UPDATE statement. 500 keeps the CASE
// expression and the IN list well within MariaDB's max_allowed_packet /
// statement-length limits while making a 5,000-user sweep 10 statements, not
// 5,000.
const diskUsageBatchChunk = 500

// dedupDiskUsageRows collapses rows to one per UserID (last wins), preserving
// first-seen order so the batch statements stay deterministic.
func dedupDiskUsageRows(rows []DiskUsageRow) []DiskUsageRow {
	seen := make(map[string]int, len(rows))
	out := make([]DiskUsageRow, 0, len(rows))
	for _, row := range rows {
		if idx, ok := seen[row.UserID]; ok {
			out[idx] = row
			continue
		}
		seen[row.UserID] = len(out)
		out = append(out, row)
	}
	return out
}

// BatchUpdateDiskUsage persists a whole disk sweep in bounded chunks (JAB-376):
// one `UPDATE … SET col = CASE id WHEN … END … WHERE id IN (…)` per chunk
// instead of one statement per account. Like UpdateDiskUsage it writes only the
// three disk columns and NEVER users.updated_at — a background sweep must not
// look like a user edit (audit noise + the server_settings-style row churn).
//
// The `WHERE id IN (chunk)` is load-bearing, not just a filter: a bare
// `CASE id WHEN … END` returns NULL for any row whose id isn't listed, so
// without the scope this would null every OTHER user's disk columns. The IN
// list restricts the UPDATE to exactly the chunk, where the CASE always matches.
func (r *userRepo) BatchUpdateDiskUsage(ctx context.Context, rows []DiskUsageRow, checkedAt time.Time) error {
	// Defensive dedup, last-wins: a duplicate id inside `CASE id WHEN … END`
	// makes MySQL silently take the FIRST match, so a data glitch (two rows for
	// one id) would corrupt the update. Collapse to one row per id first.
	rows = dedupDiskUsageRows(rows)
	for start := 0; start < len(rows); start += diskUsageBatchChunk {
		end := start + diskUsageBatchChunk
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]

		var usedCase, limitCase strings.Builder
		usedCase.WriteString("CASE `id`")
		limitCase.WriteString("CASE `id`")
		usedArgs := make([]any, 0, len(chunk)*2)
		limitArgs := make([]any, 0, len(chunk)*2)
		ids := make([]any, 0, len(chunk))
		for _, row := range chunk {
			usedCase.WriteString(" WHEN ? THEN ?")
			limitCase.WriteString(" WHEN ? THEN ?")
			usedArgs = append(usedArgs, row.UserID, row.UsedKB)
			limitArgs = append(limitArgs, row.UserID, row.LimitKB)
			ids = append(ids, row.UserID)
		}
		usedCase.WriteString(" END")
		limitCase.WriteString(" END")

		sql := "UPDATE `users` SET `disk_used_kb` = " + usedCase.String() +
			", `disk_limit_kb` = " + limitCase.String() +
			", `disk_checked_at` = ? WHERE `id` IN (?" + strings.Repeat(",?", len(ids)-1) + ")"

		args := make([]any, 0, len(usedArgs)+len(limitArgs)+1+len(ids))
		args = append(args, usedArgs...)
		args = append(args, limitArgs...)
		args = append(args, checkedAt)
		args = append(args, ids...)

		if err := r.db.WithContext(ctx).Exec(sql, args...).Error; err != nil {
			return translate(err)
		}
	}
	return nil
}

func (r *userRepo) Update(ctx context.Context, u *models.User) error {
	// Select columns explicitly to keep handlers from accidentally flipping
	// is_admin via Save(). The admin-only endpoint bypasses this repo method
	// and updates is_admin directly. kratos_identity_id is also excluded here
	// — the M20 compensating-transaction callers use LinkKratosIdentity().
	// password_hash, linux_uid and package_id are excluded too: callers load
	// the row, do slow work, then write, so those columns have single-column
	// writers (SetPasswordHash, SetLinuxUID, SetPackageID) that cannot put a
	// stale value back over a newer one.
	if err := r.db.WithContext(ctx).Model(u).Select(
		"email", "name_first", "name_last",
	).Updates(u).Error; err != nil {
		return translate(err)
	}
	return nil
}

// setColumn writes one column of one row, ErrNotFound when no row has the id.
func (r *userRepo) setColumn(ctx context.Context, id, column string, value any) error {
	res := r.db.WithContext(ctx).
		Model(&models.User{}).
		Where("id = ?", id).
		Update(column, value)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *userRepo) SetPasswordHash(ctx context.Context, id, hash string) error {
	return r.setColumn(ctx, id, "password_hash", hash)
}

func (r *userRepo) SetLinuxUID(ctx context.Context, id string, uid *uint32) error {
	return r.setColumn(ctx, id, "linux_uid", uid)
}

func (r *userRepo) SetPackageID(ctx context.Context, id string, packageID *string) error {
	return r.setColumn(ctx, id, "package_id", packageID)
}

// LinkKratosIdentity writes kratos_identity_id in isolation. Returns
// ErrNotFound if no row exists for userID so the caller can distinguish
// missing-row from update-failure and trigger the correct rollback.
func (r *userRepo) LinkKratosIdentity(ctx context.Context, userID, kratosID string) error {
	res := r.db.WithContext(ctx).
		Model(&models.User{}).
		Where("id = ?", userID).
		Update("kratos_identity_id", kratosID)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *userRepo) SetAdmin(ctx context.Context, id string, isAdmin bool) error {
	res := r.db.WithContext(ctx).
		Model(&models.User{}).
		Where("id = ?", id).
		Update("is_admin", isAdmin)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *userRepo) CountAdmins(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.WithContext(ctx).
		Model(&models.User{}).
		Where("is_admin = ?", true).
		Count(&n).Error; err != nil {
		return 0, translate(err)
	}
	return n, nil
}

func (r *userRepo) FindAdminsByEmail(ctx context.Context) ([]*models.User, error) {
	var admins []*models.User
	if err := r.db.WithContext(ctx).
		Where("is_admin = ?", true).
		Order("email ASC").
		Find(&admins).Error; err != nil {
		return nil, translate(err)
	}
	return admins, nil
}

func (r *userRepo) SetSuspended(ctx context.Context, id string, suspended bool, reason string) error {
	patch := map[string]any{
		"suspended":  suspended,
		"updated_at": time.Now().UTC(),
	}
	if suspended {
		now := time.Now().UTC()
		patch["suspended_at"] = &now
		patch["suspend_reason"] = reason
		patch["suspended_by_reseller"] = false
	} else {
		patch["suspended_at"] = gorm.Expr("NULL")
		patch["suspend_reason"] = ""
		patch["suspended_with_reseller"] = false
		patch["suspended_by_reseller"] = false
	}
	res := r.db.WithContext(ctx).
		Model(&models.User{}).
		Where("id = ?", id).
		Updates(patch)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *userRepo) SetSuspendedWithReseller(ctx context.Context, id string, suspended bool) error {
	res := r.db.WithContext(ctx).Model(&models.User{}).Where("id = ?", id).Update("suspended_with_reseller", suspended)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *userRepo) SetSSHForwardingEnabled(ctx context.Context, id string, enabled bool) error {
	res := r.db.WithContext(ctx).
		Model(&models.User{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"ssh_forwarding_enabled": enabled,
			"updated_at":             time.Now().UTC(),
		})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *userRepo) Delete(ctx context.Context, id string) error {
	// Hard delete.
	res := r.db.WithContext(ctx).Delete(&models.User{}, "id = ?", id)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// Trigger message text must stay identical to the MESSAGE_TEXT values in 000374_reseller_packages.up.sql.
const (
	triggerPackageOwnerMismatch     = "package owner does not match user parent"
	triggerResellerPackageImmutable = "reseller package ownership is immutable"
	triggerBaseNotAdminPackage      = "reseller package base must be an admin package"
)

var (
	ErrPackageOwnerMismatch     = errors.New("repository: package owner does not match user parent")
	ErrResellerPackageImmutable = errors.New("repository: reseller package ownership is immutable")
	ErrBaseNotAdminPackage      = errors.New("repository: base is not an admin package")
)

// translate maps infrastructure errors to repository sentinels. Handlers only
// need to distinguish not-found and conflict; everything else is bubbled up.
func translate(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	var my *mysql.MySQLError
	if errors.As(err, &my) && string(my.SQLState[:]) == "45000" {
		switch my.Message {
		case triggerPackageOwnerMismatch:
			return ErrPackageOwnerMismatch
		case triggerResellerPackageImmutable:
			return ErrResellerPackageImmutable
		case triggerBaseNotAdminPackage:
			return ErrBaseNotAdminPackage
		}
	}
	if errors.As(err, &my) && my.Number == 1062 {
		// 1062 = ER_DUP_ENTRY (unique-key violation)
		return ErrConflict
	}
	// Some MariaDB deployments surface constraint names in the message; a
	// cheap substring check catches the remaining duplicate-key cases even
	// if the driver doesn't give us a typed error.
	if strings.Contains(err.Error(), "Duplicate entry") {
		return ErrConflict
	}
	return err
}
