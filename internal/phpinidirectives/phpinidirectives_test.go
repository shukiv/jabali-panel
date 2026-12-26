package phpinidirectives

import (
	"sort"
	"testing"
)

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sameList(t *testing.T, name string, got, want []string) {
	t.Helper()
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
}

// The lists are what the agent accepted before they moved here. Widening one
// is a security change: it must be made on purpose, here and in this test.
func TestListsArePinned(t *testing.T) {
	sameList(t, "AdminValues", keys(AdminValues), []string{
		"memory_limit", "upload_max_filesize", "post_max_size", "max_execution_time",
		"max_input_vars", "max_input_time", "date.timezone",
		"opcache.memory_consumption", "opcache.max_accelerated_files", "opcache.revalidate_freq",
		"opcache.jit", "opcache.jit_buffer_size", "opcache.file_cache",
	})
	sameList(t, "AdminFlags", keys(AdminFlags), []string{
		"display_errors", "log_errors", "file_uploads", "opcache.enable", "opcache.validate_timestamps",
	})
	sameList(t, "Forbidden", keys(Forbidden), []string{
		"open_basedir", "disable_functions", "extension_dir", "zend_extension",
	})
	sameList(t, "OpcacheStartup", keys(OpcacheStartup), []string{
		"opcache.memory_consumption", "opcache.max_accelerated_files", "opcache.jit_buffer_size",
		"opcache.jit", "opcache.file_cache",
	})
	for d := range AdminValues {
		if AdminFlags[d] {
			t.Errorf("%s is in both allowlists: its kind would be ambiguous", d)
		}
	}
	for d := range OpcacheStartup {
		if !AdminValues[d] {
			t.Errorf("startup directive %s is not an admin value", d)
		}
	}
}

func TestAllowed(t *testing.T) {
	for _, d := range []string{"memory_limit", "opcache.enable", "opcache.file_cache", "display_errors"} {
		if !Allowed(d) {
			t.Errorf("Allowed(%q) = false", d)
		}
	}
	for _, d := range []string{"", "open_basedir", "disable_functions", "zend_extension", "unknown.directive", "memory_limit\n", "Memory_Limit"} {
		if Allowed(d) {
			t.Errorf("Allowed(%q) = true", d)
		}
	}
}

func TestValidStartupValue(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		ok          bool
	}{
		{"opcache.memory_consumption", "512", true},
		{"opcache.memory_consumption", "512M", true},
		{"opcache.memory_consumption", "512m", true},
		{"opcache.memory_consumption", "1G", false},
		{"opcache.memory_consumption", "524288K", false},
		{"opcache.memory_consumption", "512; x", false},
		{"opcache.memory_consumption", "", false},
		{"opcache.max_accelerated_files", "50000", true},
		{"opcache.max_accelerated_files", "50000K", false},
		{"opcache.jit_buffer_size", "256M", true},
		{"opcache.jit", "tracing", true},
		{"opcache.jit", "tracing\nx=1", false},
		{"opcache.file_cache", "on", true},
		{"opcache.file_cache", "/tmp", false},
		{"memory_limit", "anything", true},
	} {
		if got := ValidStartupValue(tc.name, tc.value); got != tc.ok {
			t.Errorf("ValidStartupValue(%q, %q) = %v, want %v", tc.name, tc.value, got, tc.ok)
		}
	}
}
