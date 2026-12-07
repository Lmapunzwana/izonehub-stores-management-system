# IzoneHub Stores platform — Go rewrite

Three small services and one database, replacing the Java/Spring backend:

```
browser ─► gateway :8080 ─┬─► auth   :8081   passwordless sign-in, sessions, users, grants, JWKS
                          └─► stores :8082   catalogue, inventory, receipts, requests, issuing, returns, counts, adjustments,
                                   │         reports and documents, scheduled jobs
                                   └──► PostgreSQL (the existing schema; V1–V26 untouched, V27+ added)
```

**Status:** every Java route is accounted for (`docs/PORTING_STATUS.md`): **97 ported**, 4 replaced by passwordless sign-in, 2 removed on purpose,
2 deferred (batches/expiry), 1 obsolete (unlock). The two scheduled jobs and all printed documents are ported. It has been tested against PostgreSQL
(including under the race detector) but **has not run in production or against your real data**: read "Before you rely on it" below.

## Run it
```
cp deploy/.env.example deploy/.env      # fill in values
go mod tidy                              # once: resolves dependencies (go.sum is not included)
make test                                # needs PostgreSQL: TEST_DATABASE_URL=postgres://postgres@127.0.0.1:5432/postgres
docker compose -f deploy/docker-compose.yml up --build   # compose files are untested (no Docker where this was built)
docker compose exec auth /app create-admin -email you@company.com -name "You"   # first administrator (break-glass, CLI only)
```
Without Docker: `go build ./cmd/...`, run `auth`, `stores`, `gateway` with the variables in `deploy/.env.example`
(`ENV=dev` allows an ephemeral signing key and logs emails instead of sending them). Services apply pending migrations at start
(`RUN_MIGRATIONS=false` to disable). On a database the Java app created, V1–V26 are recorded as baseline, not replayed.
`RUN_JOBS=false` disables the scheduler on a replica; `ALLOW_SYSTEM_RESET=true` enables the destructive reset (off by default).

## What is implemented
**Gateway** longest-prefix routing (so Java and Go can run side by side), CORS for the separate frontend origin, CSRF double-submit
(`XSRF-TOKEN` cookie / `X-XSRF-TOKEN` header, as the current frontend already does) plus Origin check, edge JWT verification, per-IP rate limits,
gzip, request IDs, forwarded-header sanitising, `/healthz`, `/readyz`.

**Auth** one-time code and magic link by email (hashed at rest, 5 attempts, single use; the link page needs a button press so mail scanners cannot burn it),
Google/Microsoft OIDC with PKCE (invited users only), ES256 access tokens (10 min) at `/.well-known/jwks.json`, rotating refresh tokens with reuse detection,
server-side logout, invite-only users, module- and site-scoped grants, last-administrator protection, immediate deactivation. No password is ever stored or emailed.

**Stores** items (CRUD, CSV import, purge), stores (create, close with stock returned first, reopen, manager change, delete), projects (create, close, reopen, delete,
employees), suppliers, subscription, inventory queries, expected receipts and GRN confirmation, the material-request lifecycle (create, submit, approve, central
approval, reject, dispatch, receive, cancel a draft), consumption, **material issue vouchers**, **returns** (against a voucher, standalone, and as a request), **stock adjustments**
(countersigned above a server-side threshold), **stock counts** (snapshot, count, recount, adjustment), **discrepancy resolution**, notifications, audit-log read.
All stock changes are single guarded `UPDATE`s written to an append-only ledger by a database trigger (so the Java app's writes are recorded too, as `LEGACY`).

**Reports and documents** one four-layer structure (Summary, Analysis, Underlying records, Actions) for the dashboard, five reports and three documents (GRN note,
dispatch note, stock-count audit), as JSON, PDF or CSV, scoped to the user's sites, with audited exports (`docs/REPORT_STANDARD.md`).

**Jobs** overdue expected receipts (daily from 07:00 Harare, Mon–Sat) and discrepancy escalation (hourly, once per discrepancy). Safe on several replicas.

## Behaviour that deliberately differs from the Java app (please review)
1. **No passwords.** Login screens must change (`docs/FRONTEND_CHANGES.md`). Deviates from the O&M spec §8.2 — by your decision.
2. **Receipt confirmation is guarded** (row lock + status check; a repeat returns 409). Java relied on an accidental unique key and returned a 500.
3. **Rejecting after a partial approval** releases only what is still reserved (Java released the requested quantity again).
4. **Approval no longer re-checks availability** (Java counted the request's own reservation against itself).
5. **Ownership is enforced at every step** from one rule (grants). A site manager with no stores sees **no** inventory (Java showed everything).
6. **Four eyes**: central approval of a transfer, and countersigning an adjustment, need a different person from the one who acted first (administrators exempt).
7. **Consuming stock cannot use reserved stock.** In-transit shortfalls fail loudly (Java clamped to zero silently).
8. **`SHORT` receipt lines add the received quantity to usable stock**; a fully damaged delivery no longer crashes.
9. **Over-deliveries are quarantined**: expected 10, received 12 → 10 usable and 2 frozen (Java made 12 usable *and* froze 2). Shortages still freeze the missing units as a pending claim — **open question**: those units do not physically exist; if frozen should only hold real units, shortages should record the discrepancy without freezing.
10. **Resolving a discrepancy** releases the frozen stock: "recovered" makes it usable, otherwise it is written off. A stock-count discrepancy resolves only through an adjustment.
11. **Adjustments are two-step.** The threshold is a server setting (`GET/PUT /api/settings`, default 0 = every adjustment needs a countersignature); the caller can no longer pick it. Java applied every adjustment immediately. An adjustment never takes usable stock below what is reserved. The direct freeze/adjust endpoints are gone.
12. **Issue vouchers and returns use one coherent model.** Java moved issued stock to "in transit" at the issuing store but then dispatched the return again at the project's site store, so a return could not find its stock. Now: issuing moves stock to in-transit at the issuing store; a return against the voucher comes back to **that** store (serviceable → usable, unserviceable → damaged); a standalone return goes site → Central. Returns are capped at issued minus returned minus pending. A new `POST …/close` settles the unreturned remainder as consumed. **Please confirm this matches how you operate.**
13. **Request returns are limited** to what was received and not already returned (Java had no limit) and only against a received request.
14. **Stock counts**: one open count per store; the count lists items with stock on hand; a recount that agrees with the system clears the discrepancy.
15. **Closing a store or project** is refused while requests, reservations, in-transit or frozen stock, pending returns or an open count involve it; stock on hand is returned to Central first and the store closes when that return is confirmed. Closing the last active project closes its store (Java closed the store regardless of stock). Only a draft request can be deleted (Java let an administrator delete any request, stranding its reservations).
16. **System reset** is off by default, needs an emailed code plus the phrase `RESET`, keeps the audit log and the administrator performing it, and is serialised by a database lock (Java used a password).
17. **Jobs** notify once per discrepancy / per overdue batch, not every hour for every item and manager.
18. **Reports** have a new JSON shape; the finance dashboard and stock valuation are removed until unit costs are recorded.

## Before you rely on it
- **Run `ops/data_audit.sql` on a copy of production** (duplicate GRNs, negative balances, MIV over-returns, orphan site managers, …), then `ops/validate_constraints.sql`.
  V27 maps each store 1:1 to a site and turns the three Java ownership sources into grants; V28 backfills opening ledger balances; V29 adds non-negative CHECKs as `NOT VALID`;
  V31 adds ~60 missing foreign-key indexes; V32 adds adjustment status, settings, job and step-up tables. While the Java app still runs, `quantity_reserved` is authoritative and `v_reservation_drift` is expected to be non-empty.
- The **Java app cannot yet accept Go-issued tokens** (a small Spring filter is needed), so users cannot be moved until that exists, or until every route is served by Go.
- **Not done:** costing (unit cost on movements) and finance views; passkeys (WebAuthn); batches/expiry; live testing of Google/Microsoft sign-in (token validation is unit-tested only);
  signing-key rotation tooling; rate limits shared across several gateway instances; auth still shares the Stores database. Docker/compose files were never run. `go.sum` is not shipped.
- The **frontend** must be updated for sign-in, reports and the new endpoints (`docs/FRONTEND_CHANGES.md`).

## Performance (measured, with caveats)
In-process (handler + PostgreSQL, no network), one vCPU shared by the database and the load generator, 20,000 requests / 2,000 items:
list 20 requests p50 7.6 ms · guarded stock write p50 1.0 ms (~900/s on one hot row) · site inventory (2,000 rows, unpaginated like Java) ~40 ms.
The Zimbabwe↔London round trip (~150–200 ms, not measured here) dominates what users feel. Run `make loadtest` on your hardware. I did not run the Java app, so there is no Java comparison.

## Tests
`make test` / `make race` (all pass, race-free): auth flows, OIDC validation, gateway, security, outbox, an upgrade test of a Java-created database, report structure/scoping/export tests,
and Stores integration tests for each defect and each workflow above, including concurrency (12 simultaneous confirmations → one wins; 25 simultaneous reservations on 10 units → exactly 10;
8 racing job runs → one escalation). Several rules were re-introduced on purpose to confirm the tests fail.
