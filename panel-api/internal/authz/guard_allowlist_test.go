package authz

// guardAllowlist: the files that still decide inline, and how many reads of
// AccessClaims.IsAdmin each has (60 files, 170 reads when the guard was
// added). The conversion PRs lower these to zero and then delete this list
// (ADR "central authorization").
var guardAllowlist = map[string]int{
	"internal/api/domain_php_settings.go":   1,
	"internal/api/logs.go":                  3,
	"internal/api/magic_link.go":            1,
	"internal/api/me.go":                    2,
	"internal/api/notifications_inbox.go":   6,
	"internal/api/notifications_webpush.go": 1,
	"internal/api/users.go":                 3,
}
