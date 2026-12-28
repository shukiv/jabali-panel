package packageops

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"gorm.io/gorm/schema"
)

type FieldClass int

const (
	Identity FieldClass = iota
	LowerFinite
	LowerUnlimitedOK
	LowerZeroOff
	OffOnly
	Copied
)

// ResellerFieldClasses classifies every persisted HostingPackage field.
var ResellerFieldClasses = map[string]FieldClass{
	"ID": Identity, "Name": Identity, "OwnerResellerID": Identity, "BasePackageID": Identity, "CreatedAt": Identity, "UpdatedAt": Identity,
	"DiskQuotaMB": LowerFinite, "BandwidthQuotaMB": LowerFinite,
	"MaxDomains": LowerUnlimitedOK, "MaxEmailAccounts": LowerUnlimitedOK, "MaxDatabases": LowerUnlimitedOK, "MaxDatabaseUsers": LowerUnlimitedOK,
	"MaxFTPAccounts": LowerZeroOff, "MaxBackgroundWorkers": LowerZeroOff,
	"SSHEnabled": OffOnly, "GitDeployEnabled": OffOnly, "ComposerEnabled": OffOnly,
	"CPUQuotaPercent": Copied, "MemoryLimitMB": Copied, "IOReadMbps": Copied, "IOWriteMbps": Copied, "MaxTasks": Copied,
	"MaxDockerApps": Copied, "MaxPythonApps": Copied, "DockerAppSlugs": Copied, "MaxBackups": Copied, "ScheduledBackupsEnabled": Copied,
	"MaxBackupSchedules": Copied, "AllowedBackupDestinationKinds": Copied, "BackupRetentionPolicy": Copied, "CGIEnabled": Copied,
	"WebmailEnabled": Copied, "PHPExecEnabled": Copied, "WebsiteSendsEmail": Copied, "WebmailBrandingEnabled": Copied, "RedisKeysPerCall": Copied,
	"PHPDisabledFunctions": Copied, "EgressSSHOut": Copied, "EgressSSHOutCIDRs": Copied, "TenantBackupDestinationKinds": Copied, "EgressICMP": Copied,
	"FpmMaxChildrenCap": Copied, "FpmWorkerMemMb": Copied, "FpmUserCanEdit": Copied, "FpmAdvancedMode": Copied,
	"FpmVersionDefaults": Copied, "FpmSiteMaxChildren": Copied, "PHPSettingsPolicy": Copied, "NspawnImageVersion": Copied,
}

var (
	ErrBaseNotAdminPackage = errors.New("packageops: base is not an admin package")
)

type ErrNotFinite struct{ Field string }

func (e ErrNotFinite) Error() string { return fmt.Sprintf("%s must be finite", e.Field) }

var ErrInvalidPackageName = errors.New("packageops: invalid package name")

type ErrAboveBase struct{ Field string }

func (e ErrAboveBase) Error() string { return fmt.Sprintf("%s exceeds the base package", e.Field) }

type ErrUnlimitedNotAllowed struct{ Field string }

func (e ErrUnlimitedNotAllowed) Error() string {
	return fmt.Sprintf("unlimited %s is not allowed by the base package", e.Field)
}

type ResellerPackageInput struct {
	Name                                                                                                                              *string
	DiskQuotaMB, BandwidthQuotaMB, MaxDomains, MaxEmailAccounts, MaxDatabases, MaxDatabaseUsers, MaxFTPAccounts, MaxBackgroundWorkers *uint32
	SSHEnabled, GitDeployEnabled, ComposerEnabled                                                                                     *bool
}

func Derive(base *models.HostingPackage, resellerID string, in ResellerPackageInput) (*models.HostingPackage, error) {
	if base == nil || base.OwnerResellerID != nil {
		return nil, ErrBaseNotAdminPackage
	}
	out := clone(base)
	out.ID = ids.NewULID()
	out.CreatedAt = time.Time{}
	out.UpdatedAt = time.Time{}
	out.OwnerResellerID = resellerStrptr(resellerID)
	out.BasePackageID = resellerStrptr(base.ID)
	out.Name = ""
	if err := apply(base, out, in, true); err != nil {
		return nil, err
	}
	return out, nil
}
func ApplyEdit(base, current *models.HostingPackage, in ResellerPackageInput) (*models.HostingPackage, error) {
	if base == nil || base.OwnerResellerID != nil {
		return nil, ErrBaseNotAdminPackage
	}
	if current == nil || current.OwnerResellerID == nil || current.BasePackageID == nil || *current.BasePackageID != base.ID {
		return nil, ErrBaseNotAdminPackage
	}
	out := clone(current)
	if err := apply(base, out, in, false); err != nil {
		return nil, err
	}
	return out, nil
}
func apply(base, out *models.HostingPackage, in ResellerPackageInput, deriving bool) error {
	if in.Name != nil {
		out.Name = strings.TrimSpace(*in.Name)
	} else if deriving {
		return ErrInvalidPackageName
	}
	if len([]rune(out.Name)) < 1 || len([]rune(out.Name)) > 64 {
		return ErrInvalidPackageName
	}
	for _, r := range out.Name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ErrInvalidPackageName
		}
	}
	for _, f := range []struct {
		name      string
		dst, base uint32
		in        *uint32
	}{
		{"DiskQuotaMB", out.DiskQuotaMB, base.DiskQuotaMB, in.DiskQuotaMB}, {"BandwidthQuotaMB", out.BandwidthQuotaMB, base.BandwidthQuotaMB, in.BandwidthQuotaMB},
		{"MaxDomains", out.MaxDomains, base.MaxDomains, in.MaxDomains}, {"MaxEmailAccounts", out.MaxEmailAccounts, base.MaxEmailAccounts, in.MaxEmailAccounts},
		{"MaxDatabases", out.MaxDatabases, base.MaxDatabases, in.MaxDatabases}, {"MaxDatabaseUsers", out.MaxDatabaseUsers, base.MaxDatabaseUsers, in.MaxDatabaseUsers}, {"MaxFTPAccounts", out.MaxFTPAccounts, base.MaxFTPAccounts, in.MaxFTPAccounts},
		{"MaxBackgroundWorkers", out.MaxBackgroundWorkers, base.MaxBackgroundWorkers, in.MaxBackgroundWorkers},
	} {
		v := f.dst
		if deriving {
			v = f.base
		}
		if f.in != nil {
			v = *f.in
		}
		class := ResellerFieldClasses[f.name]
		if class == LowerFinite && f.base == 0 && deriving && f.in == nil {
			return ErrNotFinite{Field: f.name}
		}
		if class == LowerFinite && v == 0 {
			return ErrNotFinite{Field: f.name}
		}
		if class == LowerUnlimitedOK && v == 0 && f.base != 0 {
			return ErrUnlimitedNotAllowed{Field: f.name}
		}
		if (class == LowerZeroOff || f.base != 0) && v > f.base {
			return ErrAboveBase{Field: f.name}
		}
		setUint(out, f.name, v)
	}
	for _, f := range []struct {
		name string
		base bool
		in   *bool
	}{{"SSHEnabled", base.SSHEnabled, in.SSHEnabled}, {"GitDeployEnabled", base.GitDeployEnabled, in.GitDeployEnabled}, {"ComposerEnabled", base.ComposerEnabled, in.ComposerEnabled}} {
		v := f.base
		if !deriving {
			v = getBool(out, f.name)
		}
		if f.in != nil {
			v = *f.in
		}
		if v && !f.base {
			return ErrAboveBase{Field: f.name}
		}
		setBool(out, f.name, v)
	}
	return nil
}
func Resync(base, derived *models.HostingPackage) (*models.HostingPackage, []string) {
	out := clone(derived)
	changed := []string{}
	before := clone(derived)
	for name, class := range ResellerFieldClasses {
		switch class {
		case Identity:
			continue
		case Copied:
			copyField(out, base, name)
		case LowerFinite:
			a, b := getUint(out, name), getUint(base, name)
			if b != 0 && (a == 0 || a > b) {
				setUint(out, name, b)
			}
		case LowerZeroOff:
			a, b := getUint(out, name), getUint(base, name)
			if a > b {
				setUint(out, name, b)
			}
		case LowerUnlimitedOK:
			a, b := getUint(out, name), getUint(base, name)
			if b != 0 && (a == 0 || a > b) {
				setUint(out, name, b)
			}
		case OffOnly:
			if !getBool(base, name) {
				setBool(out, name, false)
			}
		}
		if !reflect.DeepEqual(field(before, name), field(out, name)) {
			changed = append(changed, columnName(name))
		}
	}
	sortStrings(changed)
	return out, changed
}
func ResellerUpdateColumns() []string {
	out := []string{}
	for name, c := range ResellerFieldClasses {
		if c != Identity {
			out = append(out, columnName(name))
		}
	}
	out = append(out, "name", "updated_at")
	sortStrings(out)
	return out
}

// ChangedColumns names the columns (as ResellerUpdateColumns names them,
// without updated_at) whose values differ between before and after, sorted.
func ChangedColumns(before, after *models.HostingPackage) []string {
	changed := []string{}
	for name, class := range ResellerFieldClasses {
		if class == Identity && name != "Name" {
			continue
		}
		if !reflect.DeepEqual(field(before, name), field(after, name)) {
			changed = append(changed, columnName(name))
		}
	}
	sortStrings(changed)
	return changed
}

// EditOwned is the edit a reseller's package update runs under the
// repository's locks: ApplyEdit against the locked base, and the columns it
// changed.
func EditOwned(in ResellerPackageInput) repository.ResellerEditFunc {
	return func(base, current *models.HostingPackage) (*models.HostingPackage, []string, error) {
		out, err := ApplyEdit(base, current, in)
		if err != nil {
			return nil, nil, err
		}
		return out, ChangedColumns(current, out), nil
	}
}
func clone(p *models.HostingPackage) *models.HostingPackage {
	q := *p
	q.PHPDisabledFunctions = copyString(p.PHPDisabledFunctions)
	q.NspawnImageVersion = copyString(p.NspawnImageVersion)
	q.OwnerResellerID = copyString(p.OwnerResellerID)
	q.BasePackageID = copyString(p.BasePackageID)
	return &q
}
func copyString(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}
func resellerStrptr(s string) *string { return &s }
func field(p *models.HostingPackage, n string) any {
	return reflect.ValueOf(p).Elem().FieldByName(n).Interface()
}
func copyField(dst, src *models.HostingPackage, n string) {
	d := reflect.ValueOf(dst).Elem().FieldByName(n)
	s := reflect.ValueOf(src).Elem().FieldByName(n)
	if s.Kind() == reflect.Ptr && !s.IsNil() {
		v := reflect.New(s.Type().Elem())
		v.Elem().Set(s.Elem())
		d.Set(v)
	} else {
		d.Set(s)
	}
}
func getUint(p *models.HostingPackage, n string) uint32 {
	return uint32(reflect.ValueOf(p).Elem().FieldByName(n).Uint())
}
func setUint(p *models.HostingPackage, n string, v uint32) {
	reflect.ValueOf(p).Elem().FieldByName(n).SetUint(uint64(v))
}
func getBool(p *models.HostingPackage, n string) bool {
	return reflect.ValueOf(p).Elem().FieldByName(n).Bool()
}
func setBool(p *models.HostingPackage, n string, v bool) {
	reflect.ValueOf(p).Elem().FieldByName(n).SetBool(v)
}
func columnName(n string) string {
	t, _ := reflect.TypeOf(models.HostingPackage{}).FieldByName(n)
	tag := t.Tag.Get("gorm")
	for _, part := range strings.Split(tag, ";") {
		if strings.HasPrefix(part, "column:") {
			return strings.TrimPrefix(part, "column:")
		}
	}
	return schema.NamingStrategy{}.ColumnName("", n)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// BaseUpdater is the slice of repository.PackageRepository UpdateAdminPackage needs.
type BaseUpdater interface {
	UpdateWithResync(ctx context.Context, p *models.HostingPackage, resync repository.PackageResyncFunc, derivedColumns []string) ([]repository.DerivedChange, error)
}

// UpdateAdminPackage is the one write path for an admin package: it stores p
// and re-syncs the reseller packages derived from it in the same transaction.
// The caller fans out to the returned packages' users after it returns.
func UpdateAdminPackage(ctx context.Context, repo BaseUpdater, p *models.HostingPackage) ([]repository.DerivedChange, error) {
	return repo.UpdateWithResync(ctx, p, Resync, ResellerUpdateColumns())
}

// DerivedFanOut says which post-commit fan-outs a re-synced derived package
// needs, from its changed columns. The effective disabled-functions list
// depends on both php_disabled_functions and php_exec_enabled.
func DerivedFanOut(columns []string) (ssh, phpPools, webmail bool) {
	for _, c := range columns {
		switch c {
		case "ssh_enabled":
			ssh = true
		case "php_disabled_functions", "php_exec_enabled", "fpm_site_max_children":
			phpPools = true
		case "webmail_enabled":
			webmail = true
		}
	}
	return ssh, phpPools, webmail
}
