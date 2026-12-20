package appseccfg

import (
	"fmt"
	"time"
)

// operator_apply.go — GH #1650. The panel→agent contract for writing the
// operator before-plugin file (CRSPluginOperatorBeforePath) from the panel.
//
// panel-api runs as `jabali` (JAB-357) and cannot write /var/lib/crowdsec or
// reload crowdsec, so a row it adds (a Flarum install's scoped exclusion, or
// the admin UI in #1649) would do nothing live until root next ran
// `jabali appsec render-config`. The agent verb closes that gap.
//
// The params are the COMPLETE desired state: every exclusion and every host
// mode, read from the database in one pass. The agent renders them with
// RenderOperatorBeforeFile — the same function `render-config` uses — so the
// two writers produce byte-identical files for the same rows and never undo
// each other. Invalid rows therefore render as SKIPPED comments here too,
// rather than failing the whole apply: one stale row must not block every
// other exclusion from going live.

// OperatorApplyVerb is the agent verb that writes the operator file.
const OperatorApplyVerb = "security.appsec.operator.apply"

// MaxOperatorApplyRows bounds each list on the wire. The renderer already caps
// what it emits (and says so in the file); this only bounds the request itself.
// It sits well above the render caps, so any list the renderer would handle is
// accepted and the agent's output stays identical to render-config's.
const MaxOperatorApplyRows = 5000

// OperatorApplyParams is the request body for OperatorApplyVerb.
//
// Both lists are REQUIRED, and an empty list must be sent as [] rather than
// null. A missing key is refused instead of read as "no entries": otherwise a
// panel bug that forgot one list would silently remove every live entry of
// that kind (e.g. drop a host out of detect mode and start blocking it again).
// Build it with NewOperatorApplyParams, which never sends null.
type OperatorApplyParams struct {
	Exclusions []Exclusion `json:"exclusions"`
	HostModes  []HostMode  `json:"host_modes"`
	// LoginGatedExclusions are the WPLoginOnly entries. They travel under
	// their own key so that an agent from before the gate ignores them
	// (unknown key) and the rule stays on, rather than reading them from
	// Exclusions and dropping the rule for every request on the path.
	LoginGatedExclusions []Exclusion `json:"login_gated_exclusions,omitempty"`
	// ConditionedExclusions are the entries with an expiry, a user agent or an
	// argument condition. Their own key for the same reason: an agent from before the
	// conditions ignores it and the rule stays on. Under either key above, that
	// agent would render the entry without its conditions: wider than asked,
	// and with no end.
	ConditionedExclusions []ConditionedExclusion `json:"conditioned_exclusions,omitempty"`
}

// ConditionedExclusion is an Exclusion with a condition as it travels on the
// wire: the fields Exclusion marshals, plus the ones it keeps off the wire.
type ConditionedExclusion struct {
	Host      string `json:"host"`
	URIPrefix string `json:"uri_prefix"`
	RuleID    string `json:"rule_id"`
	Note      string `json:"note"`
	// WPLoginOnly is carried so that a row with both a login gate and a
	// condition reaches the agent's validator as it is and is refused there,
	// not rendered without the gate.
	WPLoginOnly bool   `json:"wp_login_only,omitempty"`
	UserAgent   string `json:"user_agent,omitempty"`
	UAMatch     string `json:"ua_match,omitempty"`
	ArgName     string `json:"arg_name,omitempty"`
	ArgPrefix   string `json:"arg_prefix,omitempty"`
	// ExpiresAt is a pointer so that "no expiry" is an absent key.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// NewOperatorApplyParams returns params whose lists are never nil, so they
// marshal as [] rather than null. An entry with an expiry, a user agent or an
// argument condition goes to ConditionedExclusions, a WPLoginOnly one to
// LoginGatedExclusions, the rest to Exclusions.
func NewOperatorApplyParams(list []Exclusion, modes []HostMode) OperatorApplyParams {
	if modes == nil {
		modes = []HostMode{}
	}
	p := OperatorApplyParams{Exclusions: []Exclusion{}, HostModes: modes}
	for _, e := range list {
		if HasCondition(e) {
			p.ConditionedExclusions = append(p.ConditionedExclusions, ConditionedExclusion{
				Host: e.Host, URIPrefix: e.URIPrefix, RuleID: e.RuleID, Note: e.Note, WPLoginOnly: e.WPLoginOnly,
				UserAgent: e.UserAgent, UAMatch: e.UAMatch, ArgName: e.ArgName, ArgPrefix: e.ArgPrefix, ExpiresAt: e.ExpiresAt,
			})
		} else if e.WPLoginOnly {
			p.LoginGatedExclusions = append(p.LoginGatedExclusions, e)
		} else {
			p.Exclusions = append(p.Exclusions, e)
		}
	}
	return p
}

// AllExclusions returns every entry the request carries, the gated ones
// marked WPLoginOnly again (the flag is not on the wire) and the conditioned
// ones with their conditions.
func (p OperatorApplyParams) AllExclusions() []Exclusion {
	out := make([]Exclusion, 0, len(p.Exclusions)+len(p.LoginGatedExclusions)+len(p.ConditionedExclusions))
	out = append(out, p.Exclusions...)
	for _, e := range p.LoginGatedExclusions {
		e.WPLoginOnly = true
		out = append(out, e)
	}
	for _, c := range p.ConditionedExclusions {
		out = append(out, Exclusion{
			Host: c.Host, URIPrefix: c.URIPrefix, RuleID: c.RuleID, Note: c.Note, WPLoginOnly: c.WPLoginOnly,
			UserAgent: c.UserAgent, UAMatch: c.UAMatch, ArgName: c.ArgName, ArgPrefix: c.ArgPrefix, ExpiresAt: c.ExpiresAt,
		})
	}
	return out
}

// Check refuses a request whose shape is wrong. It does not validate the rows
// themselves: RenderOperatorBeforeFile does that, one row at a time.
func (p OperatorApplyParams) Check() error {
	if p.Exclusions == nil || p.HostModes == nil {
		return fmt.Errorf("exclusions and host_modes are both required (send [] for none)")
	}
	if n := len(p.Exclusions) + len(p.LoginGatedExclusions) + len(p.ConditionedExclusions); n > MaxOperatorApplyRows {
		return fmt.Errorf("%d exclusions exceeds the limit of %d", n, MaxOperatorApplyRows)
	}
	if n := len(p.HostModes); n > MaxOperatorApplyRows {
		return fmt.Errorf("%d host modes exceeds the limit of %d", n, MaxOperatorApplyRows)
	}
	return nil
}

// OperatorApplyResult is the verb's response.
type OperatorApplyResult struct {
	// Changed is true when the file was written or removed.
	Changed bool `json:"changed"`
	// Reloaded is true when crowdsec was reloaded (or restarted) to load it.
	Reloaded bool `json:"reloaded"`
	// Skipped names why nothing was attempted (crowdsec is not installed).
	Skipped string `json:"skipped,omitempty"`
	// UnknownRules are the rule names among the exclusions that no installed
	// AppSec rule has. Such an exclusion is rendered but does nothing until a
	// rule of that name is installed.
	UnknownRules []string `json:"unknown_rules,omitempty"`
}
