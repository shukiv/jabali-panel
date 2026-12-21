package agentwire

import "time"

// WordPress database cleanup: fixes what the database scan finds, where the
// fix is mechanical and can be undone. Three steps: a plan (a preview,
// nothing is changed), an apply of the items picked from that plan, and an
// undo of one apply. No site code runs.
//
// What an apply changes:
//   - siteurl and home are set to the address the panel passes in;
//   - an external <script src> or <iframe> element is cut out of a post's
//     content or of an option value that is not PHP-serialized, only when
//     its item or its host is named;
//   - a must-use plugin file is moved out of the site, only when its item is
//     named.
//
// Everything else the scan lists is in the plan as "manual": it is shown and
// left alone.

const (
	WPDBCleanPlanCmd  = "wordpress.db_clean_plan"
	WPDBCleanApplyCmd = "wordpress.db_clean_apply"
	WPDBCleanUndoCmd  = "wordpress.db_clean_undo"
)

// Item kinds and actions.
const (
	WPDBCleanKindSiteURL  = "site_url"
	WPDBCleanKindPost     = "post"
	WPDBCleanKindOption   = "option"
	WPDBCleanKindMUPlugin = "mu_plugin"

	WPDBCleanActionFix    = "fix"
	WPDBCleanActionManual = "manual"
)

// WPDBCleanPlanParams names the install and its database, as the scan's
// params do. InstallID is the panel's id of the install. SiteURL is the
// address siteurl and home are set to: http(s)://<Domain>[/subpath].
// SiteURLUncertain is empty when the panel is sure of that address. Otherwise
// it is the domain's certificate state (pending, failed, ...): http or https
// is then not known, and siteurl and home are listed, never written.
type WPDBCleanPlanParams struct {
	OSUser      string `json:"os_user"`
	DBName      string `json:"db_name"`
	InstallPath string `json:"install_path"`
	InstallID   string `json:"install_id"`
	SiteURL     string `json:"site_url"`
	Domain      string `json:"domain"`

	SiteURLUncertain string `json:"site_url_uncertain"`
}

// WPDBCleanItem is one row or file of a plan. ID is stable within the plan:
// "post:123", "option:siteurl", "mu:loader.php". Action is fix or manual;
// Reason says what the fix does, or why the item is manual. Excerpts are at
// most 200 characters with no control characters.
//
// Host is set on an item that removes elements: the host of their src, in
// lower case and without a leading "www.". A row with elements on several
// hosts has one item per host: "post:123@cdn.example".
type WPDBCleanItem struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Table      string `json:"table"`
	RowID      string `json:"row_id"`
	Column     string `json:"column"`
	Action     string `json:"action"`
	Host       string `json:"host"`
	Reason     string `json:"reason"`
	OldExcerpt string `json:"old_excerpt"`
	NewExcerpt string `json:"new_excerpt"`
}

// WPDBCleanPlan is the preview. Truncated: there was more than the plan holds.
type WPDBCleanPlan struct {
	PlanID    string          `json:"plan_id"`
	CreatedAt time.Time       `json:"created_at"`
	Items     []WPDBCleanItem `json:"items"`
	Truncated bool            `json:"truncated"`
}

// WPDBCleanApplyParams applies items of a stored plan. Give exactly one of:
// Items (ids of "fix" items), Hosts (every "fix" item whose Host is one of
// these, an exact match), or AllFixes (the siteurl and home items, nothing
// else). Elements in posts and options go only by Items or Hosts, and
// must-use plugin files only by Items.
type WPDBCleanApplyParams struct {
	OSUser      string   `json:"os_user"`
	DBName      string   `json:"db_name"`
	InstallPath string   `json:"install_path"`
	InstallID   string   `json:"install_id"`
	PlanID      string   `json:"plan_id"`
	Items       []string `json:"items"`
	Hosts       []string `json:"hosts"`
	AllFixes    bool     `json:"all_fixes"`
}

// WPDBCleanApplyResult lists what an apply did. ObjectCacheDropIn: the site
// has a wp-content/object-cache.php, so cached values may need a flush.
type WPDBCleanApplyResult struct {
	RunID             string            `json:"run_id"`
	Applied           []string          `json:"applied"`
	Skipped           []string          `json:"skipped"`
	SkipReasons       map[string]string `json:"skip_reasons"`
	ObjectCacheDropIn bool              `json:"object_cache_drop_in"`
}

// WPDBCleanUndoParams undoes one apply.
type WPDBCleanUndoParams struct {
	OSUser      string `json:"os_user"`
	DBName      string `json:"db_name"`
	InstallPath string `json:"install_path"`
	InstallID   string `json:"install_id"`
	RunID       string `json:"run_id"`
}

// WPDBCleanUndoResult lists what an undo put back.
type WPDBCleanUndoResult struct {
	Restored          []string          `json:"restored"`
	Skipped           []string          `json:"skipped"`
	SkipReasons       map[string]string `json:"skip_reasons"`
	ObjectCacheDropIn bool              `json:"object_cache_drop_in"`
}
