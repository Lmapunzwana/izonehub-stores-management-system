# What the frontend must change

The API paths, JSON shapes, Spring-style `Page` objects, cookie names (`access_token`, `refresh_token`) and the
`XSRF-TOKEN` cookie / `X-XSRF-TOKEN` header contract are unchanged, so `src/api.js` keeps working as is
(including its 401 → `POST /api/auth/refresh` → retry flow). **Only the sign-in screens change**, because there are no passwords.

| Old | New |
|---|---|
| `POST /api/auth/login {email,password}` | `POST /api/auth/otp/request {email}` → always `202 {"status":"sent"}`, then `POST /api/auth/otp/verify {email,code}` → `200 {user, csrfToken}` and cookies |
| email link | the email also contains a link to `/api/auth/magic?token=…` (shows a "Sign in" button; the browser is then redirected to `FRONTEND_URL`) |
| forgot / reset / change password screens | remove them |
| Google / Microsoft button | navigate the browser to `/api/auth/oidc/google/start` (or `microsoft`); failures return to `FRONTEND_URL/login?error=not_invited|invalid_token|…` |
| `GET /api/auth/me` | returns `{id, fullName, email, roles[], grants[{m,r,s}]}`; `roles` keeps the old role names |
| user admin screen | `POST /api/users {fullName,email,grants:[{role,siteId?}]}` (an invitation email is sent, never a password); `PUT /api/users/{id}/grants`; `POST /api/users/{id}/deactivate|activate`; `PUT /api/users/{id}/store/{storeId}` still works |

Notes
- `access_token` lives 10 minutes; the existing refresh interceptor already handles expiry. Refresh tokens rotate on every use.
- Send an `Idempotency-Key` header (any unique string per user action) on POSTs that create or move stock; a retry with the same key
  replays the first response instead of repeating the action.
- `409` now means "already done / wrong state" (e.g. confirming a receipt twice); `422` means a stock rule refused the action.
- Material-request `approve`, `dispatch` and `receive` accept either `quantities: [..]` (positional, as before) or
  `lines: [{lineId, quantity}]` (explicit, safer).
- Removed on purpose: `POST /api/inventory/{id}/freeze` and `/adjust` (they bypassed counts and approvals).

## Reports and the dashboard (new JSON shape)
`GET /api/dashboard` and `GET /api/reports/{current-stock|grns|supplier-performance|discrepancies|project-consumption}` keep their paths and the
`from`, `to`, `storeId`, `itemId`, `category`, `format` parameters, but now return the four-layer document described in `docs/REPORT_STANDARD.md`:
`{kind, title, generatedAt, generatedBy, scope, summary:{kpis[],findings[]}, analysis[], records:{columns,rows,total,page,size}, actions[]}`.
Report and dashboard screens must be rebuilt on that shape (one generic renderer can serve all of them). `?format=csv` returns only the authorised
records; `?format=pdf` returns the formatted document. `GET /api/dashboard/executive` is the same document; `/api/dashboard/finance` no longer shows finance figures.
New read endpoints: `GET /api/discrepancies` and `GET /api/discrepancies/{id}` (every row link in a report points at one of these resource paths).

## New and changed endpoints for the remaining screens
- **Issuing / returns:** `GET|POST /api/material-issue-vouchers`, `GET …/{id}`, `POST …/{id}/returns`, `POST …/{id}/close` (new); `GET|POST /api/returns`, `POST /api/returns/{id}/confirm` (Central only);
  `POST /api/material-requests/{id}/returns` and `POST /api/material-requests/standalone-return` create a dispatched return request (Central then uses the normal `receive`).
- **Adjustments:** `POST /api/stock-adjustments` no longer takes a `countersignatureThreshold`; the response has `status` (`PENDING_COUNTERSIGNATURE` or `APPLIED`) and stock changes only when `APPLIED`.
  `POST /api/stock-adjustments/{id}/countersign` applies it. `GET|PUT /api/settings` reads/sets the threshold (administrator).
- **Stock counts:** `GET|POST /api/stock-counts`, `PUT …/{countId}/lines/{lineId}` (body `{physicalQuantity}`), `POST …/recount`, `POST …/adjustment`; `GET …/{id}/audit-report` (JSON) and `…/full-audit-pdf` (PDF).
- **Discrepancies:** `POST /api/discrepancies/{id}/resolve` with `{resolutionNotes, recovered}`.
- **Documents:** `GET /api/expected-receipts/{id}/grn` and `GET /api/material-requests/{id}/dispatch-note` return a PDF by default (`?format=json` gives the four-layer document).
- **Admin:** projects (`POST`, `PUT …/close|reopen`, `DELETE`, `POST|DELETE …/employees/{id}`, `GET /api/projects/manager/{userId}`), stores (`POST …/close`, `PUT …/reopen|manager`, `DELETE`),
  suppliers, `GET|PUT /api/subscription`, `GET /api/audit-log`, `POST /api/items/import` (multipart `file`), `DELETE /api/items/{id}/purge`, `DELETE /api/material-requests/{id}` (drafts only).
- **System reset:** `POST /api/admin/reset/code` (emails a code), then `POST /api/admin/reset {code, confirmationPhrase:"RESET"}`; only when the deployment enables it.
- Closing a store with stock returns `200` with `closing: true`; it becomes inactive when Central confirms the return. A `409` explains what blocks a closure.
