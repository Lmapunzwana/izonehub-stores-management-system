// Package stores is the Stores domain service: catalogue, inventory, receipts and material requests.
package stores

import (
	"encoding/json"
	"net/http"

	"github.com/izonehub/platform/internal/platform/idem"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

func init() { decimal.MarshalJSONWithoutQuotes = true } // quantities are JSON numbers, like Jackson's BigDecimal

type Server struct {
	pool       *pgxpool.Pool
	Router     *security.Router
	allowReset bool
}

func New(pool *pgxpool.Pool, v security.Verifier, us security.UserState) *Server {
	s := &Server{pool: pool}
	authn := func(next http.Handler) http.Handler {
		return security.Authenticate(v, us)(idem.Middleware(pool)(next))
	}
	s.Router = security.NewRouter(authn)
	s.routes()
	return s
}

func (s *Server) Handler(mw ...func(http.Handler) http.Handler) http.Handler {
	var h http.Handler = s.Router.Mux
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

func (s *Server) routes() {
	r := s.Router
	r.Handle("GET /healthz", security.Public, func(w http.ResponseWriter, req *http.Request) error {
		if err := s.pool.Ping(req.Context()); err != nil {
			return err
		}
		_, _ = w.Write([]byte("ok"))
		return nil
	})

	r.Handle("GET /api/items", security.PermItemsRead, s.listItems)
	r.Handle("GET /api/items/categories", security.PermItemsRead, s.itemCategories)
	r.Handle("GET /api/items/{id}", security.PermItemsRead, s.getItem)
	r.Handle("POST /api/items", security.PermItemsWrite, s.createItem)
	r.Handle("PUT /api/items/{id}", security.PermItemsWrite, s.updateItem)
	r.Handle("DELETE /api/items/{id}", security.PermItemsWrite, s.deactivateItem)

	r.Handle("GET /api/stores", security.PermStoresRead, s.listStores)
	r.Handle("GET /api/stores/{id}", security.PermStoresRead, s.getStore)
	r.Handle("POST /api/stores", security.PermStoresWrite, s.createStore)
	r.Handle("PUT /api/stores/{id}", security.PermStoresWrite, s.updateStore)
	r.Handle("POST /api/stores/{id}/consume", security.PermInventoryUse, s.consume)

	r.Handle("GET /api/projects", security.PermProjectsRead, s.listProjects)
	r.Handle("GET /api/projects/my-projects", security.PermProjectsRead, s.listProjects)
	r.Handle("GET /api/projects/{id}", security.PermProjectsRead, s.getProject)

	r.Handle("GET /api/inventory/site-inventory", security.PermInventoryRead, s.siteInventory)
	r.Handle("GET /api/inventory/items/{itemId}/stock", security.PermInventoryRead, s.itemStock)

	r.Handle("GET /api/expected-receipts", security.PermReceiptsRead, s.listReceipts)
	r.Handle("GET /api/expected-receipts/{id}", security.PermReceiptsRead, s.getReceipt)
	r.Handle("POST /api/expected-receipts", security.PermReceiptsWrite, s.createReceipt)
	r.Handle("PATCH /api/expected-receipts/{id}/status", security.PermReceiptsWrite, s.patchReceiptStatus)
	r.Handle("POST /api/expected-receipts/{id}/confirm", security.PermReceiptsConfirm, s.confirmReceipt)

	r.Handle("GET /api/material-requests", security.PermRequestsRead, s.listRequests)
	r.Handle("GET /api/material-requests/{id}", security.PermRequestsRead, s.getRequest)
	r.Handle("POST /api/material-requests", security.PermRequestsCreate, s.createRequest)
	r.Handle("POST /api/material-requests/{id}/submit", security.PermRequestsSubmit, s.submitRequest)
	r.Handle("POST /api/material-requests/{id}/approve", security.PermRequestsApprove, s.approveRequest)
	r.Handle("POST /api/material-requests/{id}/central-approve", security.PermRequestsCentral, s.centralApproveRequest)
	r.Handle("POST /api/material-requests/{id}/reject", security.PermRequestsReject, s.rejectRequest)
	r.Handle("POST /api/material-requests/{id}/dispatch", security.PermRequestsDisp, s.dispatchRequest)
	r.Handle("POST /api/material-requests/{id}/receive", security.PermRequestsRecv, s.receiveRequest)

	r.Handle("GET /api/discrepancies", security.PermDiscRead, s.listDiscrepancies)
	r.Handle("GET /api/discrepancies/{id}", security.PermDiscRead, s.getDiscrepancy)

	for _, p := range []string{"/api/reports/dashboard", "/api/dashboard", "/api/dashboard/executive", "/api/dashboard/finance"} {
		r.Handle("GET "+p, security.PermReportsRead, s.reportHandler("dashboard", buildDashboard))
	}
	r.Handle("GET /api/reports/current-stock", security.PermReportsRead, s.reportHandler("current-stock", buildStock))
	r.Handle("GET /api/reports/grns", security.PermReportsRead, s.reportHandler("grns", buildReceipts(false)))
	r.Handle("GET /api/reports/supplier-performance", security.PermReportsRead, s.reportHandler("supplier-performance", buildReceipts(true)))
	r.Handle("GET /api/reports/discrepancies", security.PermReportsRead, s.reportHandler("discrepancies", buildDiscrepancies))
	r.Handle("GET /api/reports/project-consumption", security.PermReportsRead, s.reportHandler("project-consumption", buildRequests))

	r.Handle("POST /api/discrepancies/{id}/resolve", security.PermDiscResolve, s.resolveDiscrepancy)

	r.Handle("GET /api/material-issue-vouchers", security.PermIssueRead, s.listMIVs)
	r.Handle("POST /api/material-issue-vouchers", security.PermIssueWrite, s.createMIV)
	r.Handle("GET /api/material-issue-vouchers/{id}", security.PermIssueRead, s.getMIV)
	r.Handle("POST /api/material-issue-vouchers/{id}/returns", security.PermReturnsWrite, s.createMIVReturn)
	r.Handle("POST /api/material-issue-vouchers/{id}/close", security.PermIssueWrite, s.closeMIV)

	r.Handle("GET /api/returns", security.PermReturnsWrite, s.listReturns)
	r.Handle("POST /api/returns", security.PermReturnsWrite, s.createReturn)
	r.Handle("POST /api/returns/{id}/confirm", security.PermReturnsConfirm, s.confirmReturn)
	r.Handle("POST /api/material-requests/standalone-return", security.PermReturnsWrite, s.standaloneReturn)
	r.Handle("POST /api/material-requests/{id}/returns", security.PermReturnsWrite, s.returnAgainstRequest)

	r.Handle("GET /api/stock-adjustments", security.PermAdjustRead, s.listAdjustments)
	r.Handle("POST /api/stock-adjustments", security.PermAdjustWrite, s.createAdjustment)
	r.Handle("GET /api/stock-adjustments/{id}", security.PermAdjustRead, s.getAdjustment)
	r.Handle("POST /api/stock-adjustments/{id}/countersign", security.PermAdjustSign, s.countersignAdjustment)
	r.Handle("GET /api/settings", security.PermAdjustSign, s.getSettings)
	r.Handle("PUT /api/settings", security.PermSettings, s.putSettings)

	r.Handle("GET /api/stock-counts", security.PermCountsRun, s.listCounts)
	r.Handle("POST /api/stock-counts", security.PermCountsRun, s.createCount)
	r.Handle("GET /api/stock-counts/{id}", security.PermCountsRun, s.getCount)
	r.Handle("PUT /api/stock-counts/{countId}/lines/{lineId}", security.PermCountsRun, s.enterCount)
	r.Handle("POST /api/stock-counts/{countId}/lines/{lineId}/recount", security.PermCountsRun, s.flagRecount)
	r.Handle("POST /api/stock-counts/{countId}/lines/{lineId}/adjustment", security.PermCountsRun, s.raiseCountAdjustment)

	r.Handle("POST /api/stores/{id}/close", security.PermStoresWrite, s.closeStore)
	r.Handle("PUT /api/stores/{id}/reopen", security.PermStoresWrite, s.reopenStore)
	r.Handle("PUT /api/stores/{id}/manager", security.PermStoresWrite, s.changeManager)
	r.Handle("DELETE /api/stores/{id}", security.PermStoresWrite, s.deleteStore)

	r.Handle("POST /api/projects", security.PermProjectsWrite, s.createProject)
	r.Handle("PUT /api/projects/{id}/close", security.PermProjectsWrite, s.closeProject)
	r.Handle("PUT /api/projects/{id}/reopen", security.PermProjectsWrite, s.reopenProject)
	r.Handle("DELETE /api/projects/{id}", security.PermProjectsWrite, s.deleteProject)
	r.Handle("POST /api/projects/{id}/employees/{employeeId}", security.PermProjectsWrite, s.projectEmployee(true))
	r.Handle("DELETE /api/projects/{id}/employees/{employeeId}", security.PermProjectsWrite, s.projectEmployee(false))
	r.Handle("GET /api/projects/manager/{userId}", security.PermProjectsRead, s.projectsOfManager)

	r.Handle("GET /api/suppliers", security.PermSuppliers, s.listSuppliers)
	r.Handle("POST /api/suppliers", security.PermSuppliers, s.saveSupplier)
	r.Handle("PUT /api/suppliers/{id}", security.PermSuppliers, s.saveSupplier)
	r.Handle("DELETE /api/suppliers/{id}", security.PermSuppliers, s.deleteSupplier)

	r.Handle("GET /api/subscription", security.PermSubRead, s.getSubscription)
	r.Handle("PUT /api/subscription", security.PermSubWrite, s.putSubscription)
	r.Handle("GET /api/audit-log", security.PermAuditRead, s.listAuditLog)

	r.Handle("POST /api/items/import", security.PermItemsWrite, s.importItems)
	r.Handle("DELETE /api/items/{id}/purge", security.PermItemsWrite, s.purgeItem)
	r.Handle("DELETE /api/material-requests/{id}", security.PermRequestsCreate, s.deleteDraftRequest)

	r.Handle("POST /api/admin/reset/code", security.PermSettings, s.resetCode)
	r.Handle("POST /api/admin/reset", security.PermSettings, s.systemReset)

	r.Handle("GET /api/expected-receipts/{id}/grn", security.PermReceiptsRead, s.grnNote)
	r.Handle("GET /api/material-requests/{id}/dispatch-note", security.PermRequestsRead, s.dispatchNote)
	r.Handle("GET /api/stock-counts/{id}/audit-report", security.PermCountsRun, s.countAudit("json"))
	r.Handle("GET /api/stock-counts/{id}/full-audit-pdf", security.PermCountsRun, s.countAudit("pdf"))

	r.Handle("GET /api/notifications", security.Authenticated, s.listNotifications)
	r.Handle("POST /api/notifications/read-all", security.Authenticated, s.readAllNotifications)
	r.Handle("POST /api/notifications/{id}/read", security.Authenticated, s.readNotification)
}

func claims(r *http.Request) *security.Claims { return security.FromContext(r.Context()) }

// writeRaw sends JSON that Postgres already built.
func writeRaw(w http.ResponseWriter, status int, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

var _ = json.Marshal
