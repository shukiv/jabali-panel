package agentwire

// WordPress file integrity check. No site code runs: wp-cli would load
// wp-config.php, mu-plugins and the site's wp-cli.yml, which is where malware
// sits on an infected site, and it could hide itself from the check.
//
//  1. wordpress.integrity_inventory: the agent reads the core version and
//     locale from wp-includes/version.php and each plugin's Version header.
//  2. panel-api fetches the official checksums from WordPress.org (the agent
//     opens no outbound HTTPS, ADR-0050).
//  3. wordpress.integrity_compare: the agent hashes the files against them,
//     reading as root through openat2 RESOLVE_BENEATH from the account's home.

const (
	WPIntegrityInventoryCmd = "wordpress.integrity_inventory"
	WPIntegrityCompareCmd   = "wordpress.integrity_compare"
	WPIntegrityRepairCmd    = "wordpress.integrity_repair"
)

// WPRepairFile is one checksum-verified official core file.
type WPRepairFile struct {
	Path    string `json:"path"`
	MD5     string `json:"md5"`
	Expect  string `json:"expect"`
	Content []byte `json:"content"`
}

// WPIntegrityRepairParams carries one bounded repair batch.
type WPIntegrityRepairParams struct {
	InstallPath        string         `json:"install_path"`
	OSUser             string         `json:"os_user"`
	RepairID           string         `json:"repair_id"`
	Version            string         `json:"version"`
	Locale             string         `json:"locale,omitempty"`
	CoreLocaleFallback bool           `json:"core_locale_fallback,omitempty"`
	Files              []WPRepairFile `json:"files"`
}

const (
	WPRepairReplaced  = "replaced"
	WPRepairCreated   = "created"
	WPRepairAlreadyOK = "already_ok"
	WPRepairRefused   = "refused"
)

const (
	WPRepairNotAllowed       = "not_allowed"
	WPRepairChecksumMismatch = "checksum_mismatch"
	WPRepairNotRegular       = "not_regular"
	WPRepairUnsafePath       = "unsafe_path"
	WPRepairTooLarge         = "too_large"
	WPRepairQuarantineFailed = "quarantine_failed"
	WPRepairQuarantineLimit  = "quarantine_limit"
	WPRepairChanged          = "changed_since_check"
)

type WPRepairFileResult struct {
	Path    string `json:"path"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

type WPIntegrityRepairReport struct {
	Files []WPRepairFileResult `json:"files"`
}

// WPIntegrityInventoryParams names the install. InstallPath must sit in the
// home of OSUser.
type WPIntegrityInventoryParams struct {
	InstallPath string `json:"install_path"`
	OSUser      string `json:"os_user"`
}

// WPIntegrityPlugin is one folder under wp-content/plugins and the Version
// header of its main file ("" when none was found).
type WPIntegrityPlugin struct {
	Slug    string `json:"slug"`
	Version string `json:"version"`
}

// WPIntegrityInventory is what the agent read. Locale is $wp_local_package,
// "" for an en_US build. The lists have no official checksums; they are there
// so a person can look at them: MUPlugins (entries of wp-content/mu-plugins),
// DropIns (PHP files directly in wp-content), PluginFiles (PHP files directly
// in wp-content/plugins; hello.php is the only official one) and Themes.
type WPIntegrityInventory struct {
	Version     string              `json:"version"`
	Locale      string              `json:"locale,omitempty"`
	Plugins     []WPIntegrityPlugin `json:"plugins"`
	MUPlugins   []string            `json:"mu_plugins"`
	DropIns     []string            `json:"drop_ins"`
	PluginFiles []string            `json:"plugin_files"`
	Themes      []string            `json:"themes"`
}

// WPIntegrityCompareParams carries the official checksums. Core maps a path
// relative to the install to its md5 (wp-content/ entries are ignored); nil
// skips the core. CoreLocaleFallback says Core is the en_US list for a locale
// WordPress.org has none for: version.php is then compared without its
// $wp_local_package line. Plugins maps a slug to its files' accepted sha256
// values; a slug not in it is not compared. Bundled names plugins to compare
// with Jabali's own copy instead (jabali-cache).
type WPIntegrityCompareParams struct {
	InstallPath        string                         `json:"install_path"`
	OSUser             string                         `json:"os_user"`
	Core               map[string]string              `json:"core,omitempty"`
	CoreLocaleFallback bool                           `json:"core_locale_fallback,omitempty"`
	Plugins            map[string]map[string][]string `json:"plugins,omitempty"`
	Bundled            []string                       `json:"bundled,omitempty"`
	// MaxBytes is what is left of the check's hashing budget; the agent
	// applies the smaller of it and its own per-call cap. 0 = its own cap.
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

// Issues a finding can have.
const (
	WPIssueModified   = "modified"    // content differs from the official file
	WPIssueMissing    = "missing"     // an official file is not there
	WPIssueUnexpected = "unexpected"  // a file the official release does not have
	WPIssueNotRegular = "not_regular" // a link, folder or device where a file belongs
	WPIssueTooLarge   = "too_large"   // over the hashing limit, not checked
)

// WPIntegrityFinding is one file, Path relative to the install (core) or to
// the plugin's folder (plugins).
type WPIntegrityFinding struct {
	Path  string `json:"path"`
	Issue string `json:"issue"`
}

// WPIntegrityPluginReport is one compared plugin. Checked counts the official
// files looked at. Unexpected lists only PHP files the release lacks: plugins
// write caches and logs into their own folder.
type WPIntegrityPluginReport struct {
	Slug     string               `json:"slug"`
	Checked  int                  `json:"checked"`
	Findings []WPIntegrityFinding `json:"findings,omitempty"`
}

// WPIntegrityReport is the compare result. Core findings cover wp-admin,
// wp-includes (any unexpected file) and the install's top folder (unexpected
// PHP files only; wp-config.php is the site's own). Truncated: a findings list
// hit its cap.
type WPIntegrityReport struct {
	CoreChecked int                       `json:"core_checked"`
	Core        []WPIntegrityFinding      `json:"core,omitempty"`
	Plugins     []WPIntegrityPluginReport `json:"plugins,omitempty"`
	Truncated   bool                      `json:"truncated,omitempty"`
	Hashed      int64                     `json:"hashed"` // bytes this call hashed
}
