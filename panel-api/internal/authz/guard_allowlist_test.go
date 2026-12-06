package authz

// guardAllowlist: the files that still decide inline, and how many reads of
// AccessClaims.IsAdmin each has (60 files, 170 reads when the guard was
// added). The conversion PRs lower these to zero and then delete this list
// (ADR "central authorization").
var guardAllowlist = map[string]int{
	"internal/api/applications.go":                1,
	"internal/api/applications_cache.go":          1,
	"internal/api/applications_cache_settings.go": 4,
	"internal/api/cron.go":                        4,
	"internal/api/docker_apps.go":                 5,
	"internal/api/docker_apps_user.go":            2,
	"internal/api/domain_composer.go":             1,
	"internal/api/domain_git.go":                  1,
	"internal/api/domain_php_pool.go":             2,
	"internal/api/domain_php_settings.go":         5,
	"internal/api/files.go":                       1,
	"internal/api/logs.go":                        3,
	"internal/api/magic_link.go":                  1,
	"internal/api/me.go":                          2,
	"internal/api/notifications_inbox.go":         6,
	"internal/api/notifications_webpush.go":       1,
	"internal/api/php_pools.go":                   12,
	"internal/api/python_apps.go":                 4,
	"internal/api/shared_resources.go":            2,
	"internal/api/terminal.go":                    2,
	"internal/api/users.go":                       3,
	"internal/api/wordpress.go":                   6,
}
