# Porting status: Java routes → Go

Java routes extracted: 106. DEFERRED: 2, OBSOLETE: 1, PORTED: 97, REMOVED: 2, REPLACED: 4.

PORTED means the route exists in the Go services. Where behaviour deliberately differs from Java it is listed in README.md ("Behaviour that deliberately differs"). Report, dashboard and document routes keep their paths but return the four-layer shape (docs/REPORT_STANDARD.md).

| Area | Verb | Path | Status |
|---|---|---|---|
| AuditLog | GET | `/api/audit-log` | PORTED |
| Auth | POST | `/api/auth/change-password` | REPLACED — no passwords exist |
| Auth | POST | `/api/auth/forgot-password` | REPLACED — no passwords exist; request a sign-in code instead |
| Auth | POST | `/api/auth/login` | REPLACED — passwordless sign-in (`/api/auth/otp/request` + `/api/auth/otp/verify`, magic link, OIDC) |
| Auth | POST | `/api/auth/logout` | PORTED |
| Auth | GET | `/api/auth/me` | PORTED |
| Auth | POST | `/api/auth/refresh` | PORTED |
| Auth | POST | `/api/auth/reset-password` | REPLACED — no passwords exist |
| Batch | GET | `/api/batches` | DEFERRED — batch/serial data is not maintained by any workflow and is not linked to stock quantities |
| Dashboard | GET | `/api/dashboard` | PORTED |
| Dashboard | GET | `/api/dashboard/executive` | PORTED |
| Dashboard | GET | `/api/dashboard/finance` | PORTED |
| Discrepancy | GET | `/api/discrepancies` | PORTED |
| Discrepancy | GET | `/api/discrepancies/{id}` | PORTED |
| Discrepancy | POST | `/api/discrepancies/{id}/resolve` | PORTED |
| ExpectedReceipt | GET | `/api/expected-receipts` | PORTED |
| ExpectedReceipt | POST | `/api/expected-receipts` | PORTED |
| ExpectedReceipt | GET | `/api/expected-receipts/{id}` | PORTED |
| ExpectedReceipt | POST | `/api/expected-receipts/{id}/confirm` | PORTED |
| ExpectedReceipt | GET | `/api/expected-receipts/{id}/grn` | PORTED |
| ExpectedReceipt | PATCH | `/api/expected-receipts/{id}/status` | PORTED |
| Expiry | GET | `/api/inventory/expiring` | DEFERRED — depends on batch data; the Java report fabricated quantities |
| InventoryQuery | GET | `/api/inventory/items/{itemId}/stock` | PORTED |
| InventoryQuery | GET | `/api/inventory/site-inventory` | PORTED |
| InventoryQuery | POST | `/api/inventory/{inventoryId}/adjust` | REMOVED on purpose — see above |
| InventoryQuery | POST | `/api/inventory/{inventoryId}/freeze` | REMOVED on purpose — bypassed counts and approvals; use stock counts and countersigned adjustments |
| Issuance | GET | `/api/material-issue-vouchers` | PORTED |
| Issuance | POST | `/api/material-issue-vouchers` | PORTED |
| Issuance | GET | `/api/material-issue-vouchers/{id}` | PORTED |
| Issuance | POST | `/api/material-issue-vouchers/{id}/returns` | PORTED |
| Item | GET | `/api/items` | PORTED |
| Item | POST | `/api/items` | PORTED |
| Item | GET | `/api/items/categories` | PORTED |
| Item | POST | `/api/items/import` | PORTED |
| Item | DELETE | `/api/items/{id}` | PORTED |
| Item | GET | `/api/items/{id}` | PORTED |
| Item | PUT | `/api/items/{id}` | PORTED |
| Item | DELETE | `/api/items/{id}/purge` | PORTED |
| MaterialRequest | GET | `/api/material-requests` | PORTED |
| MaterialRequest | POST | `/api/material-requests` | PORTED |
| MaterialRequest | POST | `/api/material-requests/standalone-return` | PORTED |
| MaterialRequest | DELETE | `/api/material-requests/{id}` | PORTED |
| MaterialRequest | GET | `/api/material-requests/{id}` | PORTED |
| MaterialRequest | POST | `/api/material-requests/{id}/approve` | PORTED |
| MaterialRequest | POST | `/api/material-requests/{id}/central-approve` | PORTED |
| MaterialRequest | POST | `/api/material-requests/{id}/dispatch` | PORTED |
| MaterialRequest | GET | `/api/material-requests/{id}/dispatch-note` | PORTED |
| MaterialRequest | POST | `/api/material-requests/{id}/receive` | PORTED |
| MaterialRequest | POST | `/api/material-requests/{id}/reject` | PORTED |
| MaterialRequest | POST | `/api/material-requests/{id}/returns` | PORTED |
| MaterialRequest | POST | `/api/material-requests/{id}/submit` | PORTED |
| Notification | GET | `/api/notifications` | PORTED |
| Notification | POST | `/api/notifications/read-all` | PORTED |
| Notification | POST | `/api/notifications/{id}/read` | PORTED |
| Project | GET | `/api/projects` | PORTED |
| Project | POST | `/api/projects` | PORTED |
| Project | GET | `/api/projects/manager/{userId}` | PORTED |
| Project | GET | `/api/projects/my-projects` | PORTED |
| Project | DELETE | `/api/projects/{id}` | PORTED |
| Project | GET | `/api/projects/{id}` | PORTED |
| Project | PUT | `/api/projects/{id}/close` | PORTED |
| Project | DELETE | `/api/projects/{id}/employees/{employeeId}` | PORTED |
| Project | POST | `/api/projects/{id}/employees/{employeeId}` | PORTED |
| Project | PUT | `/api/projects/{id}/reopen` | PORTED |
| Report | GET | `/api/reports/current-stock` | PORTED |
| Report | GET | `/api/reports/discrepancies` | PORTED |
| Report | GET | `/api/reports/grns` | PORTED |
| Report | GET | `/api/reports/project-consumption` | PORTED |
| Report | GET | `/api/reports/supplier-performance` | PORTED |
| Return | GET | `/api/returns` | PORTED |
| Return | POST | `/api/returns` | PORTED |
| Return | POST | `/api/returns/{id}/confirm` | PORTED |
| StockAdjustment | GET | `/api/stock-adjustments` | PORTED |
| StockAdjustment | POST | `/api/stock-adjustments` | PORTED |
| StockAdjustment | GET | `/api/stock-adjustments/{id}` | PORTED |
| StockAdjustment | POST | `/api/stock-adjustments/{id}/countersign` | PORTED |
| StockCount | GET | `/api/stock-counts` | PORTED |
| StockCount | POST | `/api/stock-counts` | PORTED |
| StockCount | PUT | `/api/stock-counts/{countId}/lines/{lineId}` | PORTED |
| StockCount | POST | `/api/stock-counts/{countId}/lines/{lineId}/adjustment` | PORTED |
| StockCount | POST | `/api/stock-counts/{countId}/lines/{lineId}/recount` | PORTED |
| StockCount | GET | `/api/stock-counts/{id}` | PORTED |
| StockCount | GET | `/api/stock-counts/{id}/audit-report` | PORTED |
| StockCount | GET | `/api/stock-counts/{id}/full-audit-pdf` | PORTED |
| Store | GET | `/api/stores` | PORTED |
| Store | POST | `/api/stores` | PORTED |
| Store | DELETE | `/api/stores/{id}` | PORTED |
| Store | GET | `/api/stores/{id}` | PORTED |
| Store | PUT | `/api/stores/{id}` | PORTED |
| Store | POST | `/api/stores/{id}/close` | PORTED |
| Store | POST | `/api/stores/{id}/consume` | PORTED |
| Store | PUT | `/api/stores/{id}/manager` | PORTED |
| Store | PUT | `/api/stores/{id}/reopen` | PORTED |
| Subscription | GET | `/api/subscription` | PORTED |
| Subscription | PUT | `/api/subscription` | PORTED |
| Supplier | GET | `/api/suppliers` | PORTED |
| Supplier | POST | `/api/suppliers` | PORTED |
| Supplier | DELETE | `/api/suppliers/{id}` | PORTED |
| Supplier | PUT | `/api/suppliers/{id}` | PORTED |
| SystemReset | POST | `/api/admin/reset` | PORTED (changed) — disabled unless ALLOW_SYSTEM_RESET=true; needs an emailed code and the phrase RESET |
| User | GET | `/api/users` | PORTED |
| User | POST | `/api/users` | PORTED |
| User | GET | `/api/users/{id}` | PORTED |
| User | POST | `/api/users/{id}/deactivate` | PORTED |
| User | PUT | `/api/users/{id}/store/{storeId}` | PORTED |
| User | POST | `/api/users/{id}/unlock` | OBSOLETE — no passwords, so no lockouts |

## Routes that exist only in Go

- `GET /.well-known/jwks.json`
- `GET /api/auth/magic`
- `GET /api/auth/oidc/{}/callback`
- `GET /api/auth/oidc/{}/start`
- `GET /api/reports/dashboard`
- `GET /api/settings`
- `GET /healthz`
- `POST /api/admin/reset/code`
- `POST /api/auth/magic/confirm`
- `POST /api/auth/otp/request`
- `POST /api/auth/otp/verify`
- `POST /api/material-issue-vouchers/{}/close`
- `POST /api/users/{}/activate`
- `POST /api/users/{}/sessions/revoke`
- `PUT /api/settings`
- `PUT /api/users/{}/grants`
