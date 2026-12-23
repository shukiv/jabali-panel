package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// BackgroundWorkerRepository is data access for background workers (GH #2878).
type BackgroundWorkerRepository interface {
	Create(ctx context.Context, w *models.BackgroundWorker) error
	FindByID(ctx context.Context, id string) (*models.BackgroundWorker, error)
	ListByUserID(ctx context.Context, userID string) ([]*models.BackgroundWorker, error)
	ListAll(ctx context.Context) ([]*models.BackgroundWorker, error)
	CountByUserID(ctx context.Context, userID string) (int64, error)
	// Update writes every editable column of w (a fixed list, so a new column
	// is never dropped silently). ErrNotFound when the row is gone.
	Update(ctx context.Context, w *models.BackgroundWorker) error
	// SetLastError writes only last_error (nil clears it), so an apply
	// outcome never overwrites a concurrent edit of the other columns.
	SetLastError(ctx context.Context, id string, msg *string) error
	Delete(ctx context.Context, id string) error
	// Transaction runs fn on a repository bound to one transaction.
	Transaction(ctx context.Context, fn func(BackgroundWorkerRepository) error) error
	// LockOwner takes a row lock on the user (SELECT ... FOR UPDATE), so two
	// transactions that count then insert for the same owner run one after
	// the other. Only meaningful inside Transaction.
	LockOwner(ctx context.Context, userID string) error
}

type backgroundWorkerRepo struct{ db *gorm.DB }

func NewBackgroundWorkerRepository(db *gorm.DB) BackgroundWorkerRepository {
	return &backgroundWorkerRepo{db: db}
}

func (r *backgroundWorkerRepo) Create(ctx context.Context, w *models.BackgroundWorker) error {
	return translate(r.db.WithContext(ctx).Create(w).Error)
}

func (r *backgroundWorkerRepo) FindByID(ctx context.Context, id string) (*models.BackgroundWorker, error) {
	var w models.BackgroundWorker
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &w, nil
}

func (r *backgroundWorkerRepo) ListByUserID(ctx context.Context, userID string) ([]*models.BackgroundWorker, error) {
	var ws []*models.BackgroundWorker
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at DESC").Find(&ws).Error; err != nil {
		return nil, err
	}
	return ws, nil
}

func (r *backgroundWorkerRepo) ListAll(ctx context.Context) ([]*models.BackgroundWorker, error) {
	var ws []*models.BackgroundWorker
	if err := r.db.WithContext(ctx).Order("created_at DESC").Find(&ws).Error; err != nil {
		return nil, err
	}
	return ws, nil
}

func (r *backgroundWorkerRepo) CountByUserID(ctx context.Context, userID string) (int64, error) {
	var n int64
	if err := r.db.WithContext(ctx).Model(&models.BackgroundWorker{}).Where("user_id = ?", userID).Count(&n).Error; err != nil {
		return 0, err
	}
	return n, nil
}

func (r *backgroundWorkerRepo) Update(ctx context.Context, w *models.BackgroundWorker) error {
	w.UpdatedAt = time.Now()
	// Marshalled here: a map update does not run the model's json serializer.
	argv, err := json.Marshal(w.Argv)
	if err != nil {
		return fmt.Errorf("encode argv: %w", err)
	}
	res := r.db.WithContext(ctx).Model(&models.BackgroundWorker{}).Where("id = ?", w.ID).Updates(map[string]interface{}{
		"name":          w.Name,
		"argv":          string(argv),
		"workdir":       w.Workdir,
		"env_enc":       w.EnvEnc,
		"restart":       w.Restart,
		"restart_sec":   w.RestartSec,
		"memory_max_mb": w.MemoryMaxMB,
		"cpu_quota_pct": w.CPUQuotaPct,
		"enabled":       w.Enabled,
		"last_error":    w.LastError,
		"updated_at":    w.UpdatedAt,
	})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		// MariaDB reports 0 changed rows for an identical update: tell that
		// from a missing row.
		var n int64
		if err := r.db.WithContext(ctx).Model(&models.BackgroundWorker{}).Where("id = ?", w.ID).Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
	}
	return nil
}

func (r *backgroundWorkerRepo) SetLastError(ctx context.Context, id string, msg *string) error {
	return translate(r.db.WithContext(ctx).Model(&models.BackgroundWorker{}).Where("id = ?", id).Update("last_error", msg).Error)
}

func (r *backgroundWorkerRepo) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&models.BackgroundWorker{}, "id = ?", id).Error
}

func (r *backgroundWorkerRepo) Transaction(ctx context.Context, fn func(BackgroundWorkerRepository) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&backgroundWorkerRepo{db: tx})
	})
}

func (r *backgroundWorkerRepo) LockOwner(ctx context.Context, userID string) error {
	var id string
	if err := r.db.WithContext(ctx).Raw("SELECT id FROM users WHERE id = ? FOR UPDATE", userID).Scan(&id).Error; err != nil {
		return err
	}
	if id == "" {
		return ErrNotFound
	}
	return nil
}
