package settingsops

import (
	"reflect"
	"sort"
	"strings"

	"gorm.io/gorm/schema"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ChangedFields returns the database/settings names whose values differ and
// the new values of changed boolean switches. Values of all other fields are
// deliberately excluded because settings may contain secrets.
func ChangedFields(before, after *models.ServerSettings) (fields []string, switches map[string]bool) {
	switches = make(map[string]bool)
	if before == nil || after == nil {
		return []string{}, switches
	}

	bv, av := reflect.ValueOf(before).Elem(), reflect.ValueOf(after).Elem()
	typeOf := bv.Type()
	for i := 0; i < typeOf.NumField(); i++ {
		f := typeOf.Field(i)
		// Interface() panics on unexported fields; a future one must not break every settings save.
		if !f.IsExported() || f.Name == "ID" || f.Name == "CreatedAt" || f.Name == "UpdatedAt" {
			continue
		}
		gormTag := f.Tag.Get("gorm")
		if gormTag == "-" || strings.HasPrefix(gormTag, "-;") || strings.Contains(gormTag, ";-;") {
			continue
		}
		name := settingFieldName(f, gormTag)
		oldValue, newValue := bv.Field(i), av.Field(i)
		if !reflect.DeepEqual(oldValue.Interface(), newValue.Interface()) {
			fields = append(fields, name)
			if newValue.Kind() == reflect.Bool {
				switches[name] = newValue.Bool()
			} else if newValue.Kind() == reflect.Pointer && newValue.Type().Elem().Kind() == reflect.Bool && !newValue.IsNil() {
				switches[name] = newValue.Elem().Bool()
			}
		}
	}
	sort.Strings(fields)
	return fields, switches
}

func settingFieldName(f reflect.StructField, gormTag string) string {
	for _, option := range strings.Split(gormTag, ";") {
		if column, ok := strings.CutPrefix(option, "column:"); ok && column != "" {
			return column
		}
	}
	if jsonName := strings.Split(f.Tag.Get("json"), ",")[0]; jsonName != "" && jsonName != "-" {
		return jsonName
	}
	return schema.NamingStrategy{}.ColumnName("", f.Name)
}
