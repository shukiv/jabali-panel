package repository

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// CRSHostModeRepository stores operator-set per-host AppSec modes (GH #1641).
type CRSHostModeRepository interface {
	List(ctx context.Context) ([]models.CRSHostMode, error)
	ListStored(ctx context.Context) ([]models.CRSHostMode, error)
	// Upsert sets the mode for a host, replacing any existing row for that host
	// (host is unique — a host has at most one mode).
	Upsert(ctx context.Context, m *models.CRSHostMode) error
	DeleteByHost(ctx context.Context, host string) error
}

type crsHostModeRepo struct{ db *gorm.DB }

func NewCRSHostModeRepository(db *gorm.DB) CRSHostModeRepository {
	return &crsHostModeRepo{db: db}
}

// List returns the effective modes. Stored rows win over domain switches.
// Read errors never return a partial set that could remove live protection.
func (r *crsHostModeRepo) List(ctx context.Context) ([]models.CRSHostMode, error) {
	stored, err := r.ListStored(ctx)
	if err != nil {
		return nil, fmt.Errorf("list stored host modes: %w", err)
	}
	names, err := NewDomainRepository(r.db).ListWafDetectNames(ctx)
	if err != nil {
		return nil, err
	}
	byHost := make(map[string]models.CRSHostMode, len(stored)+2*len(names))
	for _, row := range stored {
		row.Host = strings.ToLower(row.Host)
		byHost[row.Host] = row
	}
	for _, name := range names {
		for _, host := range []string{strings.ToLower(name), "www." + strings.ToLower(name)} {
			if _, exists := byHost[host]; !exists {
				byHost[host] = models.CRSHostMode{Host: host, Mode: "detect", Note: "Edit Domain → Security: detection-only"}
			}
		}
	}
	out := make([]models.CRSHostMode, 0, len(byHost))
	for _, row := range byHost {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

// ListStored returns table rows only, for operations that mutate stored modes.
func (r *crsHostModeRepo) ListStored(ctx context.Context) ([]models.CRSHostMode, error) {
	var out []models.CRSHostMode
	err := r.db.WithContext(ctx).Order("host asc").Find(&out).Error
	return out, err
}

// Upsert writes the row, updating mode/note/updated_at on the existing host
// rather than inserting a duplicate (uq_crs_host_mode). The ULID of a
// pre-existing row is preserved.
func (r *crsHostModeRepo) Upsert(ctx context.Context, m *models.CRSHostMode) error {
	return r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "host"}},
			DoUpdates: clause.AssignmentColumns([]string{"mode", "note", "updated_at"}),
		}).
		Create(m).Error
}

// DeleteByHost removes the host's mode. It returns ErrNotFound when no row
// matched, so `clear` can never print "full blocking restored" for a host that
// was never in a mode (a hardening-restore action must not lie about success) —
// or, worse, for a typo that left the real detect row live.
func (r *crsHostModeRepo) DeleteByHost(ctx context.Context, host string) error {
	res := r.db.WithContext(ctx).
		Where("host = ?", host).
		Delete(&models.CRSHostMode{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}
