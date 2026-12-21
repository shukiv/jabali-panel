package models

import (
	"reflect"
	"strings"
	"testing"
)

// GORM's create callback puts a field's `default:` tag over a zero value and
// writes it back onto the struct, also under Select("*"). A non-zero default
// tag therefore turns an explicit 0 (or "") into the default on create: a
// package made with 0 backup schedules was stored with 1. WebmailEnabled set
// the precedent of no tag plus a default every creator applies; the six fields
// of ApplyNewPackageDefaults follow it. A default of 0 or of the empty
// string, and no default, are harmless: the default is the zero value itself.
func TestHostingPackage_NoNonZeroDefaultTag(t *testing.T) {
	typ := reflect.TypeOf(HostingPackage{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		for _, part := range strings.Split(f.Tag.Get("gorm"), ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(part), ":")
			if !strings.EqualFold(name, "default") {
				continue
			}
			if v := strings.Trim(value, `'"`); v != "" && v != "0" {
				t.Errorf("%s has gorm default:%s: an explicit zero value would be stored as %s on create. Drop the tag and add the field to ApplyNewPackageDefaults", f.Name, value, v)
			}
		}
	}
}
