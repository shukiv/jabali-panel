package phppoolops

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2964: a pool's INI settings come from two layers. The administrator's
// (php_pool_ini_overrides) wins and is the ceiling of the tenant's (the
// OPcache form, php_pool_tenant_opcache). Everything that renders or applies a
// pool reads the merged set.

// opcacheSizeDirectives are the tenant-settable directives where the smaller of
// the two layers wins, so a tenant can lower the administrator's value but
// never raise it.
var opcacheSizeDirectives = map[string]bool{
	"opcache.memory_consumption":    true,
	"opcache.max_accelerated_files": true,
	"opcache.jit_buffer_size":       true,
}

// tenantOpcacheDirectives are the seven directives the tenant's OPcache form
// can set; no other directive has a tenant layer.
var tenantOpcacheDirectives = map[string]bool{
	"opcache.enable":                true,
	"opcache.validate_timestamps":   true,
	"opcache.memory_consumption":    true,
	"opcache.max_accelerated_files": true,
	"opcache.revalidate_freq":       true,
	"opcache.jit":                   true,
	"opcache.jit_buffer_size":       true,
}

// IsTenantOpcacheDirective reports whether the OPcache form can set directive.
func IsTenantOpcacheDirective(directive string) bool { return tenantOpcacheDirectives[directive] }

// tenantBounds are the flat limits of the tenant's OPcache form, in the units
// IniSizeValue returns (bytes for memory and the JIT buffer). They hold in the
// merge too, so a row that did not come through the form (a restored backup)
// cannot size a pool past them.
var tenantBounds = map[string][2]uint64{
	"opcache.memory_consumption":    {8 << 20, 512 << 20},
	"opcache.max_accelerated_files": {100, 1000000},
	"opcache.jit_buffer_size":       {8 << 20, 256 << 20},
	"opcache.revalidate_freq":       {0, 3600},
}

// TenantValueInBounds reports whether a tenant row's value is within the form's
// flat limits. The maximum is checked only when checkMax is set: with an
// administrator's value, that value is the maximum and the merge applies it.
// A value that does not parse for a limited directive is out of bounds.
func TenantValueInBounds(directive, value string, checkMax bool) bool {
	b, limited := tenantBounds[directive]
	if !limited {
		return true
	}
	n, ok := IniSizeValue(directive, value)
	return ok && n >= b[0] && (!checkMax || n <= b[1])
}

// IsOpcacheSizeDirective reports whether the tenant's value is capped by the
// administrator's.
func IsOpcacheSizeDirective(directive string) bool { return opcacheSizeDirectives[directive] }

// IniSizeValue reads a size directive's value: digits with an optional K, M or G
// suffix ("999", "999M", "64m"). A bare opcache.memory_consumption is megabytes,
// as PHP reads it; a bare file count or buffer size is itself. ok is false for
// anything else.
func IniSizeValue(directive, v string) (n uint64, ok bool) {
	s := strings.TrimSpace(v)
	mult := uint64(1)
	if directive == "opcache.memory_consumption" {
		mult = 1 << 20
	}
	if s != "" {
		switch s[len(s)-1] {
		case 'k', 'K':
			mult, s = 1<<10, s[:len(s)-1]
		case 'm', 'M':
			mult, s = 1<<20, s[:len(s)-1]
		case 'g', 'G':
			mult, s = 1<<30, s[:len(s)-1]
		}
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, false
	}
	return n * mult, true
}

// EffectiveIniOverrides merges the administrator's rows with the tenant's.
// One layer set: that row. Both set: the smaller value for a size directive,
// the administrator's row for any other. Administrator order first, then the
// tenant-only directives sorted by name.
func EffectiveIniOverrides(admin, tenant []models.PHPPoolIniOverride) []models.PHPPoolIniOverride {
	adminHas := make(map[string]bool, len(admin))
	for _, a := range admin {
		adminHas[a.Directive] = true
	}
	byDir := make(map[string]models.PHPPoolIniOverride, len(tenant))
	for _, t := range tenant {
		// Where the administrator set a size, the smaller-value rule below is the
		// ceiling; the flat maximum is the ceiling where there is none. Either
		// way a value under the form's minimum is not applied.
		if !TenantValueInBounds(t.Directive, t.Value, !adminHas[t.Directive]) {
			continue
		}
		byDir[t.Directive] = t
	}
	out := make([]models.PHPPoolIniOverride, 0, len(admin)+len(tenant))
	seen := make(map[string]bool, len(admin))
	for _, a := range admin {
		seen[a.Directive] = true
		t, both := byDir[a.Directive]
		if both && opcacheSizeDirectives[a.Directive] {
			tv, tok := IniSizeValue(a.Directive, t.Value)
			av, aok := IniSizeValue(a.Directive, a.Value)
			if tok && aok && tv < av {
				out = append(out, t)
				continue
			}
		}
		out = append(out, a)
	}
	var rest []string
	for dir := range byDir {
		if !seen[dir] {
			rest = append(rest, dir)
		}
	}
	sort.Strings(rest)
	for _, dir := range rest {
		out = append(out, byDir[dir])
	}
	return out
}

// LayeredOverrides is the pool INI repository the server runs with. Its own
// methods are the administrator's layer, unchanged (the admin list, create,
// update and delete use those); ListEffectiveByPool adds the tenant's layer.
type LayeredOverrides struct {
	repository.PHPPoolIniOverrideRepository
	Tenant repository.PHPPoolTenantOpcacheRepository
}

// NewLayeredOverrides wraps the administrator's repository with the tenant's.
func NewLayeredOverrides(admin repository.PHPPoolIniOverrideRepository, tenant repository.PHPPoolTenantOpcacheRepository) *LayeredOverrides {
	return &LayeredOverrides{PHPPoolIniOverrideRepository: admin, Tenant: tenant}
}

// ListEffectiveByPool returns the merged set for a pool.
func (l *LayeredOverrides) ListEffectiveByPool(ctx context.Context, poolID string) ([]models.PHPPoolIniOverride, error) {
	admin, err := l.PHPPoolIniOverrideRepository.ListByPool(ctx, poolID)
	if err != nil {
		return nil, err
	}
	if l.Tenant == nil {
		return admin, nil
	}
	rows, err := l.Tenant.ListByPool(ctx, poolID)
	if err != nil {
		return nil, fmt.Errorf("list tenant opcache: %w", err)
	}
	tenant := make([]models.PHPPoolIniOverride, len(rows))
	for i := range rows {
		tenant[i] = rows[i].AsIniOverride()
	}
	return EffectiveIniOverrides(admin, tenant), nil
}

type effectiveLister interface {
	ListEffectiveByPool(ctx context.Context, poolID string) ([]models.PHPPoolIniOverride, error)
}

// ListEffective reads the merged INI set of a pool from repo. A repository
// that is not layered (a test fake) has only the administrator's layer.
func ListEffective(ctx context.Context, repo repository.PHPPoolIniOverrideRepository, poolID string) ([]models.PHPPoolIniOverride, error) {
	if l, ok := repo.(effectiveLister); ok {
		return l.ListEffectiveByPool(ctx, poolID)
	}
	return repo.ListByPool(ctx, poolID)
}
