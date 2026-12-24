package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ErrUserBackupDestinationLimit is returned by Create when the account
// already holds the maximum number of destinations.
var ErrUserBackupDestinationLimit = errors.New("repository: tenant backup destination limit reached")

// UserBackupDestinationRepository is data access for tenants' own backup
// destinations (GH #2907). Every method is scoped to one account: a row of
// another account is ErrNotFound, never a different error. Secrets are stored
// sealed; this layer never sees the plaintext.
type UserBackupDestinationRepository interface {
	// List returns the account's destinations, oldest first.
	List(ctx context.Context, userID string) ([]models.UserBackupDestination, error)
	// Get returns one of the account's destinations; ErrNotFound otherwise.
	Get(ctx context.Context, userID, id string) (*models.UserBackupDestination, error)
	// Create inserts row (row.UserID is the owner). The count and the insert
	// run in one transaction holding the owner's users row, so two parallel
	// creates cannot pass the cap together. ErrUserBackupDestinationLimit at
	// max rows; ErrConflict when the name is taken.
	Create(ctx context.Context, row *models.UserBackupDestination, max int) error
	// Update writes every mutable column of row, NULLs included (a cleared
	// secret or host key is stored as NULL). ErrNotFound when the account has
	// no such row; ErrConflict when the new name is taken.
	Update(ctx context.Context, row *models.UserBackupDestination) error
	// Delete removes one of the account's destinations; ErrNotFound otherwise.
	Delete(ctx context.Context, userID, id string) error
}

type userBackupDestinationRepo struct{ db *gorm.DB }

func NewUserBackupDestinationRepository(db *gorm.DB) UserBackupDestinationRepository {
	return &userBackupDestinationRepo{db: db}
}

func (r *userBackupDestinationRepo) List(ctx context.Context, userID string) ([]models.UserBackupDestination, error) {
	var rows []models.UserBackupDestination
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at, id").Find(&rows).Error; err != nil {
		return nil, translate(err)
	}
	return rows, nil
}

func (r *userBackupDestinationRepo) Get(ctx context.Context, userID, id string) (*models.UserBackupDestination, error) {
	var row models.UserBackupDestination
	if err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).First(&row).Error; err != nil {
		return nil, translate(err)
	}
	return &row, nil
}

func (r *userBackupDestinationRepo) Create(ctx context.Context, row *models.UserBackupDestination, max int) error {
	now := time.Now().UTC()
	row.CreatedAt, row.UpdatedAt = now, now
	return translate(r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var owner models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", row.UserID).First(&owner).Error; err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&models.UserBackupDestination{}).Where("user_id = ?", row.UserID).Count(&n).Error; err != nil {
			return err
		}
		if int(n) >= max {
			return ErrUserBackupDestinationLimit
		}
		return tx.Create(row).Error
	}))
}

func (r *userBackupDestinationRepo) Update(ctx context.Context, row *models.UserBackupDestination) error {
	// A map, not the struct: GORM skips zero values when updating from a
	// struct, so a cleared secret or host key would silently stay.
	var secret any
	if row.SecretEnc != nil {
		secret = row.SecretEnc
	}
	var hostKey any
	if row.SFTPHostKey != nil {
		hostKey = *row.SFTPHostKey
	}
	res := r.db.WithContext(ctx).Model(&models.UserBackupDestination{}).
		Where("id = ? AND user_id = ?", row.ID, row.UserID).
		Updates(map[string]any{
			"name":              row.Name,
			"sftp_host":         row.SFTPHost,
			"sftp_port":         row.SFTPPort,
			"sftp_user":         row.SFTPUser,
			"sftp_path":         row.SFTPPath,
			"sftp_key_name":     row.SFTPKeyName,
			"sftp_host_key":     hostKey,
			"s3_endpoint":       row.S3Endpoint,
			"s3_bucket":         row.S3Bucket,
			"s3_prefix":         row.S3Prefix,
			"s3_region":         row.S3Region,
			"s3_access_key_id":  row.S3AccessKeyID,
			"secret_enc":        secret,
			"repo_password_enc": row.RepoPasswordEnc,
			"updated_at":        time.Now().UTC(),
		})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *userBackupDestinationRepo) Delete(ctx context.Context, userID, id string) error {
	res := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).Delete(&models.UserBackupDestination{})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}
