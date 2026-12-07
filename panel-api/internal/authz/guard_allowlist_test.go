package authz

// guardAllowlist: the files that still decide inline, and how many reads of
// AccessClaims.IsAdmin each has (60 files, 170 reads when the guard was
// added). The conversion PRs lower these to zero and then delete this list
// (ADR "central authorization").
var guardAllowlist = map[string]int{
	"internal/api/domain_php_settings.go": 1,
}
