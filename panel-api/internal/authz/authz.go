// Package authz decides who may act on which account and which resources
// (ADR "central authorization", slice 0 of the reseller work).
//
// Today every answer reduces to "an admin, or the caller is the owner", or to
// "an admin" for CanManageServer, or to "an admin, or an act-as session" for
// CanBypassTenantPHPPolicy. The questions keep separate names on
// purpose: a reseller will later manage its own users' accounts without
// managing the server, and then only this package changes, not the handlers
// that ask.
//
// An act-as request (an admin acting as a tenant) carries the TARGET user's
// claims, so a decision is made for the target, as before.
package authz

import "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"

// Caller is who a request acts as.
type Caller struct {
	UserID              string
	IsAdmin             bool
	IsReseller          bool
	ImpersonatedBy      string
	ImpersonatorIsAdmin bool
	Source              auth.AuthSource
}

// FromClaims builds the caller from a request's claims. Nil claims give a
// caller with no rights at all.
func FromClaims(cl *auth.AccessClaims) Caller {
	if cl == nil {
		return Caller{}
	}
	return Caller{
		UserID:              cl.UserID,
		IsAdmin:             cl.IsAdmin,
		IsReseller:          cl.IsReseller,
		ImpersonatedBy:      cl.ImpersonatedBy,
		ImpersonatorIsAdmin: cl.ImpersonatorIsAdmin,
		Source:              cl.Source,
	}
}

// CanActOnUser reports whether the caller may manage the account userID
// itself: its profile, password, package, suspension, usage.
func CanActOnUser(c Caller, userID string) bool {
	return c.IsAdmin || isCaller(c, userID)
}

// CanActOnResource reports whether the caller may read or change a resource
// (a domain, database, mailbox, app ...) owned by ownerID.
func CanActOnResource(c Caller, ownerID string) bool {
	return c.IsAdmin || isCaller(c, ownerID)
}

// CanManageServer reports whether the caller runs the server: it may change
// server-wide and admin-only settings (a domain's rate limits or raw nginx
// directives, for example), and the limits and policies the admin sets for
// tenants do not apply to it. A reseller will not run the server, and an
// act-as request is the tenant.
func CanManageServer(c Caller) bool {
	return c.IsAdmin
}

// CanManageCustomers reports whether an authenticated reseller may manage
// customer accounts. Impersonated requests never inherit reseller authority.
func CanManageCustomers(c Caller) bool {
	return c.IsReseller && !c.IsAdmin && c.ImpersonatedBy == ""
}

// CanBypassTenantPHPPolicy reports whether the caller may set a domain's
// PHP directives free of the owner's package PHP settings policy: an admin,
// or an act-as session (ADR-0128, "Exception: per-domain PHP settings
// policy"). An admin has no separate page for a domain's PHP settings and
// opens the owner's page through act-as. Ownership is still checked apart.
//
// SECURITY: ImpersonatedBy != "" no longer proves that an admin started the
// session once L3 lets resellers log in as customers. Check the recorded
// impersonator role so a reseller acting as its customer cannot bypass the
// server's PHP policy. This is deliberately not built on CanManageServer,
// which stays false during act-as.
func CanBypassTenantPHPPolicy(c Caller) bool {
	return c.IsAdmin || (c.ImpersonatedBy != "" && c.ImpersonatorIsAdmin)
}

// CanRepairSiteFiles grants core repair to administrators, including an
// administrator acting as a tenant. Resellers acting as customers do not pass.
func CanRepairSiteFiles(c Caller) bool {
	return c.IsAdmin || (c.ImpersonatedBy != "" && c.ImpersonatorIsAdmin)
}

// CanCleanSiteDatabase grants cleanup only to an administrator, including
// one acting as the owner of the install.
func CanCleanSiteDatabase(c Caller) bool {
	return c.IsAdmin || (c.ImpersonatedBy != "" && c.ImpersonatorIsAdmin)
}

func isCaller(c Caller, userID string) bool {
	return c.UserID != "" && c.UserID == userID
}

// Scope is the set of accounts whose rows a list may show.
type Scope struct {
	// All: every account's rows.
	All bool
	// UserIDs: only these accounts' rows (when All is false).
	UserIDs []string
}

// ListScope is what the caller's lists may show: everything for an admin,
// the caller's own rows otherwise, nothing for a caller with no identity.
// A reseller gets its own rows only (never All) until L2.
func ListScope(c Caller) Scope {
	switch {
	case c.IsAdmin:
		return Scope{All: true}
	case c.UserID != "":
		return Scope{UserIDs: []string{c.UserID}}
	default:
		return Scope{}
	}
}

// Includes reports whether the scope covers userID's rows.
func (s Scope) Includes(userID string) bool {
	if s.All {
		return true
	}
	for _, id := range s.UserIDs {
		if id != "" && id == userID {
			return true
		}
	}
	return false
}
