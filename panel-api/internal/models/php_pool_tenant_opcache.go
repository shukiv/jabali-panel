package models

import "time"

// PHPPoolTenantOpcache is one OPcache directive the pool's owner chose in the
// OPcache form (GH #2964). It is the tenant layer; the administrator's layer is
// PHPPoolIniOverride, and the administrator's value is the tenant's ceiling.
type PHPPoolTenantOpcache struct {
	ID        string    `gorm:"type:char(26);primaryKey" json:"id"`
	PoolID    string    `gorm:"type:char(26);not null" json:"pool_id"`
	Directive string    `gorm:"type:varchar(64);not null" json:"directive"`
	Value     string    `gorm:"type:varchar(255);not null" json:"value"`
	Kind      string    `gorm:"type:enum('value','flag');not null;default:'value'" json:"kind"`
	CreatedAt time.Time `gorm:"type:datetime(6);not null" json:"created_at"`
	UpdatedAt time.Time `gorm:"type:datetime(6);not null" json:"updated_at"`
}

func (PHPPoolTenantOpcache) TableName() string { return "php_pool_tenant_opcache" }

// AsIniOverride returns the row in the admin layer's shape, for the merge.
func (t PHPPoolTenantOpcache) AsIniOverride() PHPPoolIniOverride {
	return PHPPoolIniOverride{ID: t.ID, PoolID: t.PoolID, Directive: t.Directive, Value: t.Value, Kind: t.Kind, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}
}
