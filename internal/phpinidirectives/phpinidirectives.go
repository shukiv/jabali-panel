// Package phpinidirectives is the one list of php.ini directives a PHP pool
// ini override may set. panel-api checks an override against it before it
// saves one and before it sends the stored rows to the agent; the agent checks
// them again before it renders the pool (it is the last gate). A directive in
// neither allowlist is refused.
//
// The maps are read-only: never modify them at run time.
package phpinidirectives

import "regexp"

// AdminValues are the directives a pool may set as php_admin_value.
var AdminValues = map[string]bool{
	"memory_limit":        true,
	"upload_max_filesize": true,
	"post_max_size":       true,
	"max_execution_time":  true,
	"max_input_vars":      true,
	"max_input_time":      true,
	"date.timezone":       true,
	// GH #1332 OPcache / JIT controls (per-pool = per-user,version). Values
	// are clamped/validated by the panel endpoint before they reach here; this
	// allowlist is the final gate on the directive NAMES. opcache.jit takes a
	// CRTO string ("tracing"/"function"/"off"); the others are byte/int sizes.
	"opcache.memory_consumption":    true,
	"opcache.max_accelerated_files": true,
	"opcache.revalidate_freq":       true,
	"opcache.jit":                   true,
	"opcache.jit_buffer_size":       true,
	// on/off only; the agent renders the slug's own folder for on.
	OpcacheFileCache: true,
}

// AdminFlags are the directives a pool may set as php_admin_flag, on or off.
var AdminFlags = map[string]bool{
	"display_errors": true,
	"log_errors":     true,
	"file_uploads":   true,
	// GH #1332 OPcache on/off + timestamp validation (per-pool).
	"opcache.enable":              true,
	"opcache.validate_timestamps": true,
}

// Forbidden are directives that must never appear in overrides, even if they
// pass the allowlist check. Belt-and-suspenders defense.
var Forbidden = map[string]bool{
	"open_basedir":      true,
	"disable_functions": true,
	"extension_dir":     true,
	"zend_extension":    true,
}

// OpcacheFileCache turns a pool's OPcache file cache on or off. It is kind
// value, never a flag, and only an administrator sets it.
const OpcacheFileCache = "opcache.file_cache"

// OpcacheStartup are the OPcache directives the FPM master reads only at
// startup (GH #2466). The FPM master allocates OPcache's shared memory, its
// file table and the JIT buffer once, at startup, from php.ini and the scan
// dirs, before it reads any pool. A pool's php_admin_value is applied later,
// in each worker, so a value there for one of these directives changes
// nothing: every master on a box ran with the server-wide
// 15-jabali-opcache.ini, whatever its pool said (PHP 8.5 refuses
// opcache.memory_consumption there outright). opcache.jit belongs here too:
// JIT can only be switched on at startup.
//
// So a pool's override for these goes into its own scan dir instead,
// /etc/php/<ver>/jabali-ext/<slug>, which fpm-exec adds after the FPM conf.d:
// the master reads it at startup and it wins over the server-wide value.
//
// Each value must match its pattern: a size (an optional K/M/G suffix, which
// PHP's own parsing accepts and an admin's raw override may carry), a count,
// or a JIT mode word or number. Nothing an ini file could read as more.
// opcache.memory_consumption is a number of megabytes, not a byte size: PHP
// reads "1G" as 1 MB, which is under its minimum, and starts with the built-in
// 128 MB, and it reads "524288K" as 524288 MB. Only an M suffix is harmless.
var OpcacheStartup = map[string]*regexp.Regexp{
	"opcache.memory_consumption":    regexp.MustCompile(`^[0-9]{1,9}[Mm]?$`),
	"opcache.max_accelerated_files": regexp.MustCompile(`^[0-9]{1,9}$`),
	"opcache.jit_buffer_size":       regexp.MustCompile(`^[0-9]{1,9}[KMGkmg]?$`),
	"opcache.jit":                   regexp.MustCompile(`^[A-Za-z0-9]{1,16}$`),
	// The admin's on/off for the pool's OPcache file cache. The value is never
	// a path: on renders the slug's own folder under the agent's cache root.
	OpcacheFileCache: regexp.MustCompile(`^(on|off)$`),
}

// Allowed reports whether a pool override may set name at all: it is in one
// of the allowlists and not forbidden.
func Allowed(name string) bool {
	return (AdminValues[name] || AdminFlags[name]) && !Forbidden[name]
}

// ValidStartupValue reports whether value is well-formed for name when name is
// a startup directive. These values are written into an ini file, so only
// plain sizes, counts and JIT mode words pass. Any other name passes.
func ValidStartupValue(name, value string) bool {
	re, ok := OpcacheStartup[name]
	return !ok || re.MatchString(value)
}
