package agentwire

// WordPress database scan: a read-only look for common injections in a
// site's database. No site code runs and nothing is changed. The findings are
// heuristic: "suspicious", not "infected".
//
// The database name comes from the panel record; the table prefix from the
// site's wp-config.php.

const WPDBScanCmd = "wordpress.db_scan"

// WPDBScanParams names the install and its database. InstallPath must sit in
// the home of OSUser. Domain is the site's host name; AlsoWWW accepts
// www.<Domain> as the site's own host too.
type WPDBScanParams struct {
	OSUser      string `json:"os_user"`
	DBName      string `json:"db_name"`
	InstallPath string `json:"install_path"`
	Domain      string `json:"domain"`
	AlsoWWW     bool   `json:"also_www"`
}

// Checks a finding can come from.
const (
	WPDBCheckSiteURL       = "site_url"       // siteurl or home points at another host
	WPDBCheckOptionScript  = "option_script"  // script-like content in an option
	WPDBCheckPostScript    = "post_script"    // script-like content in a post
	WPDBCheckAdmins        = "admins"         // every administrator (informational)
	WPDBCheckMissingPlugin = "missing_plugin" // an active plugin whose file is not there
	WPDBCheckMUPlugin      = "mu_plugin"      // a must-use plugin file (informational)
)

// WPDBFinding is one row or file to look at. Excerpt is at most 200
// characters with no control characters.
type WPDBFinding struct {
	Check   string `json:"check"`
	Table   string `json:"table"`
	RowID   string `json:"row_id"`
	Column  string `json:"column"`
	Excerpt string `json:"excerpt"`
	Reason  string `json:"reason"`
}

// WPDBScanChecked counts the rows the scan covered.
type WPDBScanChecked struct {
	Options int64 `json:"options"`
	Posts   int64 `json:"posts"`
	Users   int64 `json:"users"`
}

// WPDBScanResult is the scan's answer. Truncated: a check hit its row limit.
type WPDBScanResult struct {
	Findings  []WPDBFinding   `json:"findings"`
	Checked   WPDBScanChecked `json:"checked"`
	Truncated bool            `json:"truncated"`
}
