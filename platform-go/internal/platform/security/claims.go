// Package security implements tokens, roles/permissions and the HTTP middleware that enforces them.
package security

import "strings"

// Grant is one role held by a user, optionally limited to a single site. Site "*" means all sites.
type Grant struct {
	Module string `json:"m"`
	Role   string `json:"r"`
	Site   string `json:"s"`
}

// Claims are carried in the access token.
type Claims struct {
	Sub    string  `json:"sub"`
	SID    string  `json:"sid"`
	Email  string  `json:"email"`
	Name   string  `json:"name"`
	Grants []Grant `json:"grants"`
	TV     int     `json:"tv"`
	Iss    string  `json:"iss"`
	Iat    int64   `json:"iat"`
	Exp    int64   `json:"exp"`
}

const (
	ModStores = "stores"
	ModOM     = "om"

	RoleAdmin       = "SYSTEM_ADMINISTRATOR"
	RoleCentral     = "CENTRAL_STORE_MANAGER"
	RoleSite        = "SITE_STORE_MANAGER"
	RoleStoresOff   = "STORES_OFFICER"
	RoleProcurement = "PROCUREMENT_OFFICER"
	RoleViewer      = "VIEWER"
)

// Permissions. Anything starting "om." belongs to the O&M module.
const (
	PermItemsRead       = "items.read"
	PermItemsWrite      = "items.write"
	PermStoresRead      = "stores.read"
	PermStoresWrite     = "stores.write"
	PermInventoryRead   = "inventory.read"
	PermInventoryUse    = "inventory.consume"
	PermReceiptsRead    = "receipts.read"
	PermReceiptsWrite   = "receipts.write"
	PermReceiptsConfirm = "receipts.confirm"
	PermRequestsRead    = "requests.read"
	PermRequestsCreate  = "requests.create"
	PermRequestsSubmit  = "requests.submit"
	PermRequestsApprove = "requests.approve"
	PermRequestsCentral = "requests.central_approve"
	PermRequestsReject  = "requests.reject"
	PermRequestsDisp    = "requests.dispatch"
	PermRequestsRecv    = "requests.receive"
	PermProjectsRead    = "projects.read"
	PermCostsRead       = "costs.read"
	PermUsersAdmin      = "users.admin"
	PermReportsRead     = "reports.read"
	PermReportsExport   = "reports.export"
	PermDiscRead        = "discrepancies.read"
	PermDiscResolve     = "discrepancies.resolve"
	PermIssueRead       = "issue.read"
	PermIssueWrite      = "issue.write"
	PermReturnsWrite    = "returns.write"
	PermReturnsConfirm  = "returns.confirm"
	PermAdjustRead      = "adjust.read"
	PermAdjustWrite     = "adjust.write"
	PermAdjustSign      = "adjust.countersign"
	PermCountsRun       = "counts.run"
	PermProjectsWrite   = "projects.write"
	PermSuppliers       = "suppliers.manage"
	PermSubRead         = "subscription.read"
	PermSubWrite        = "subscription.write"
	PermAuditRead       = "audit.read"
	PermSettings        = "settings.write"
)

// Sentinel route markers for Router.Handle.
const (
	Public        = "@public"        // no authentication
	Authenticated = "@authenticated" // any signed-in user
)

var allStores = []string{
	PermItemsRead, PermItemsWrite, PermStoresRead, PermStoresWrite, PermInventoryRead, PermInventoryUse,
	PermReceiptsRead, PermReceiptsWrite, PermReceiptsConfirm, PermRequestsRead, PermRequestsCreate,
	PermRequestsSubmit, PermRequestsApprove, PermRequestsCentral, PermRequestsReject, PermRequestsDisp,
	PermRequestsRecv, PermProjectsRead, PermCostsRead, PermUsersAdmin, PermReportsRead, PermReportsExport, PermDiscRead,
	PermDiscResolve, PermIssueRead, PermIssueWrite, PermReturnsWrite, PermReturnsConfirm, PermAdjustRead, PermAdjustWrite, PermAdjustSign,
	PermCountsRun, PermProjectsWrite, PermSuppliers, PermSubRead, PermSubWrite, PermAuditRead, PermSettings,
}

// the central manager is administrator-like for stores work, but cannot change the subscription or global settings
func withoutAdminOnly(in []string) []string {
	var out []string
	for _, p := range in {
		if p != PermSubWrite && p != PermSettings {
			out = append(out, p)
		}
	}
	return out
}

var rolePerms = map[string]map[string]bool{}

func init() {
	def := func(role string, perms ...string) {
		m := map[string]bool{}
		for _, p := range perms {
			m[p] = true
		}
		rolePerms[role] = m
	}
	def(RoleAdmin, allStores...)
	def(RoleCentral, withoutAdminOnly(allStores)...)
	def(RoleSite, PermItemsRead, PermStoresRead, PermInventoryRead, PermInventoryUse, PermReceiptsRead,
		PermRequestsRead, PermRequestsCreate, PermRequestsSubmit, PermRequestsApprove, PermRequestsReject,
		PermRequestsDisp, PermRequestsRecv, PermProjectsRead, PermReportsRead, PermReportsExport, PermDiscRead,
		PermIssueRead, PermIssueWrite, PermReturnsWrite, PermAdjustRead, PermAdjustWrite, PermCountsRun)
	def(RoleStoresOff, PermItemsRead, PermStoresRead, PermInventoryRead, PermReceiptsRead, PermReceiptsWrite,
		PermReceiptsConfirm, PermRequestsRead, PermRequestsDisp, PermRequestsRecv, PermProjectsRead, PermCostsRead,
		PermReportsRead, PermReportsExport, PermDiscRead)
	def(RoleProcurement, PermItemsRead, PermStoresRead, PermInventoryRead, PermReceiptsRead, PermReceiptsWrite,
		PermCostsRead, PermProjectsRead, PermReportsRead, PermSuppliers)
	def(RoleViewer, PermItemsRead, PermStoresRead, PermInventoryRead, PermReceiptsRead, PermRequestsRead, PermProjectsRead, PermReportsRead, PermDiscRead)
}

// KnownRole reports whether role is defined.
func KnownRole(role string) bool { _, ok := rolePerms[role]; return ok }

func permModule(perm string) string {
	if strings.HasPrefix(perm, "om.") {
		return ModOM
	}
	return ModStores
}

// Can reports whether the user holds perm for site ("" = any site).
func (c *Claims) Can(perm, site string) bool {
	mod := permModule(perm)
	for _, g := range c.Grants {
		if g.Module != mod || !rolePerms[g.Role][perm] {
			continue
		}
		if site == "" || g.Site == "*" || g.Site == site {
			return true
		}
	}
	return false
}

// SitesFor returns (true, nil) if perm applies to all sites, else the specific site ids.
func (c *Claims) SitesFor(perm string) (all bool, sites []string) {
	mod := permModule(perm)
	seen := map[string]bool{}
	for _, g := range c.Grants {
		if g.Module != mod || !rolePerms[g.Role][perm] {
			continue
		}
		if g.Site == "*" {
			return true, nil
		}
		if !seen[g.Site] {
			seen[g.Site] = true
			sites = append(sites, g.Site)
		}
	}
	return false, sites
}

// HasRole reports whether the user holds role on any site.
func (c *Claims) HasRole(role string) bool {
	for _, g := range c.Grants {
		if g.Role == role {
			return true
		}
	}
	return false
}

// HasRoleOn reports whether the user holds role for site (or for all sites).
func (c *Claims) HasRoleOn(role, site string) bool {
	for _, g := range c.Grants {
		if g.Role == role && (g.Site == "*" || g.Site == site) {
			return true
		}
	}
	return false
}
