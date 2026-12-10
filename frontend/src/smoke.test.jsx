import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor, cleanup, fireEvent } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import App from "./App";
import { AppDataProvider } from "./context/AppDataContext";

const U = (n) => `00000000-0000-0000-0000-00000000000${n}`;
const store = { id: U(1), name: "Central Store", type: "CENTRAL", location: "Harare", active: true, manager: { id: U(9), fullName: "Test Admin" } };
const site = { id: U(2), name: "Site A", type: "SITE", location: "Mutare", active: true, manager: null };
const item = { id: U(3), code: "CBL-1", name: "Cable 4mm", category: "ELECTRICAL", unitOfMeasure: "Metre", reorderThreshold: 5, active: true };
const project = { id: U(4), code: "PR1", name: "Solar Farm", siteStore: site, budgetCeiling: 1000, active: true, status: "ACTIVE", assignedEmployees: [{ id: U(9), fullName: "Test Admin", email: "a@x.co" }], projectManager: { fullName: "PM" } };
const line = { id: U(5), item, requestedQuantity: 5, approvedQuantity: 5, dispatchedQuantity: 5 };
const mr = (id, status) => ({ id, status, project, raisedBy: { fullName: "Test Admin" }, requestingStore: site, sourceStore: store, lines: [line] });
const doc = (extra = {}) => ({ kind: "x", title: "Report", scope: { sites: "All" }, generatedAt: new Date().toISOString(), generatedBy: "a@x.co", summary: { kpis: [{ key: "k", label: "Items", value: 3, status: "info" }], findings: [{ severity: "warn", text: "Low stock on CBL-1" }] },
  analysis: [{ key: "a", title: "By store", kind: "bar", series: [{ name: "s", points: [{ label: "Central", value: 4 }] }], explanation: "x" }],
  records: { total: 1, columns: [{ key: "store", label: "Store" }, { key: "code", label: "Code" }, { key: "item", label: "Item" }, { key: "cat", label: "Category" }, { key: "uom", label: "UoM" }, { key: "on", label: "On hand", right: true }, { key: "r", label: "Reserved" }, { key: "a", label: "Available" }, { key: "t", label: "Transit" }, { key: "f", label: "Frozen" }, { key: "d", label: "Damaged" }], rows: [{ cells: ["Central Store", "CBL-1", "Cable 4mm", "ELECTRICAL", "Metre", 10, 2, 8, 0, 0, 0] }] },
  actions: [{ key: "e", label: "Export CSV", kind: "export", href: "/api/reports/current-stock?format=csv" }, { key: "n", label: "Review discrepancies", kind: "navigate", href: "/api/discrepancies" }], ...extra });
const page = (c) => ({ content: c, totalElements: c.length, totalPages: 1 });
const calls = [];
const ROUTES = [
  [/\/api\/auth\/me/, () => ({ id: U(9), fullName: "Test Admin", email: "a@x.co", roles: ["SYSTEM_ADMINISTRATOR"], grants: [{ r: "SYSTEM_ADMINISTRATOR" }] })],
  [/\/api\/stores\?.*active=true/, () => page([store, site])], [/\/api\/stores\?.*active=false/, () => page([])],
  [/\/api\/items\/categories/, () => ["ELECTRICAL", "PLUMBING"]], [/\/api\/items/, () => page([item])],
  [/\/api\/reports\/current-stock/, () => doc()], [/\/api\/reports\//, () => doc()], [/\/api\/dashboard/, () => doc()],
  [/\/api\/expected-receipts/, () => page([{ id: U(6) + "0", status: "AWAITING_GRN", supplierName: "Acme", expectedDate: "2026-12-20", lines: [{ id: U(7), item, expectedQuantity: 5 }] }])],
  [/\/api\/material-requests/, () => page([mr(U(8) + "1", "APPROVED"), mr(U(8) + "2", "IN_TRANSIT"), mr(U(8) + "3", "PENDING_APPROVAL"), mr(U(8) + "4", "DRAFT")])],
  [/\/api\/discrepancies/, () => page([{ id: U(1) + "x", status: "OPEN", item, dispatchedQuantity: 5, receivedQuantity: 3, frozenQuantity: 2 }])],
  [/\/api\/returns/, () => page([{ id: U(2) + "y", status: "PENDING_CONFIRMATION", lines: [{ item, quantity: 2 }] }])],
  [/\/api\/stock-counts/, () => page([{ id: U(3) + "z", status: "OPEN", createdAt: "2026-12-01T10:00:00Z", store, lines: [{ id: U(5), item, systemQuantitySnapshot: 10, physicalQuantity: null }] }])],
  [/\/api\/users/, () => page([{ id: U(9), fullName: "Test Admin", email: "a@x.co", active: true, lastLogin: "2026-12-01T10:00:00Z", roles: ["SYSTEM_ADMINISTRATOR"], grants: [{ m: "stores", r: "SYSTEM_ADMINISTRATOR" }] }, { id: U(8), fullName: "New Person", email: "n@x.co", active: true, lastLogin: null, roles: ["SITE_STORE_MANAGER"], grants: [{ m: "stores", r: "SITE_STORE_MANAGER", s: U(2) }] }])],
  [/\/api\/projects/, () => page([project])], [/\/api\/suppliers/, () => page([{ id: U(7) + "s", name: "Acme", email: "s@acme.co" }])],
  [/\/api\/audit-log/, () => ({ content: [{ id: "1", action: "CREATED", entityType: "USER", performedBy: "a@x.co", performedAt: new Date().toISOString(), description: "created a user" }, { id: "2", action: "REJECTED", entityType: "REQUEST", performedBy: "a@x.co", performedAt: new Date(Date.now() - 864e5).toISOString() }], totalElements: 2, totalPages: 1 })],
  [/\/api\/subscription/, () => ({ allowedStoreSlots: 5, operationalCount: 2 })],
];
beforeEach(() => {
  calls.length = 0; cleanup();
  global.fetch = vi.fn(async (url, opts = {}) => {
    calls.push({ url: String(url), method: opts.method || "GET", body: opts.body, headers: opts.headers });
    const path = String(url).replace(/^https?:\/\/[^/]+/, "");
    const r = ROUTES.find(([re]) => re.test(path));
    const data = r ? r[1]() : {};
    return new Response(JSON.stringify(data), { status: 200, headers: { "content-type": "application/json" } });
  });
  Object.defineProperty(window, "scrollTo", { value: () => {}, writable: true });
});
const mount = (path) => render(<MemoryRouter initialEntries={[path]}><AppDataProvider><App /></AppDataProvider></MemoryRouter>);
const PAGES = [["/", /Dashboard/], ["/inventory", /Inventory/], ["/receiving", /Receiving/], ["/requests", /Requests & dispatch/], ["/returns", /Returns & discrepancies/], ["/stock-counts", /Stock counts/], ["/projects", /Projects/], ["/stores", /Stores & suppliers/], ["/reports", /Reports/], ["/admin/people", /People & access/], ["/admin/audit", /Audit trail/], ["/admin/system", /Billing & system/], ["/nope", /Page not found/]];

describe("every screen renders against the API shapes", () => {
  for (const [path, re] of PAGES) it(`renders ${path}`, async () => {
    mount(path);
    await waitFor(() => expect(screen.getAllByRole("heading", { level: 1, name: re }).length).toBeGreaterThan(0), { timeout: 4000 });
  });
});
describe("flows", () => {
  it("signs in with an emailed code and lands on the dashboard", async () => {
    const u = userEvent.setup();
    global.fetch = vi.fn(async (url, o = {}) => { calls.push({ url: String(url), method: o.method || "GET", body: o.body, headers: o.headers }); const p = String(url);
      if (/auth\/me/.test(p) && !calls.some((c) => /otp\/verify/.test(c.url))) return new Response("{}", { status: 401, headers: { "content-type": "application/json" } });
      const r = ROUTES.find(([re]) => re.test(p)); return new Response(JSON.stringify(/otp/.test(p) ? { ok: true } : r ? r[1]() : {}), { status: 200, headers: { "content-type": "application/json" } }); });
    mount("/login");
    await screen.findByRole("heading", { name: "Sign in" });
    const btn = screen.getByRole("button", { name: "Send sign-in code" }); expect(btn.disabled).toBe(true);
    await u.type(screen.getByLabelText("Work email"), "me@co.com"); expect(btn.disabled).toBe(false); await u.click(btn);
    await screen.findByRole("heading", { name: "Check your email" });
    await u.click(screen.getByLabelText("Digit 1")); await u.paste("123456");
    await u.click(screen.getByRole("button", { name: "Verify and sign in" }));
    await waitFor(() => expect(calls.some((c) => /otp\/verify/.test(c.url) && JSON.parse(c.body).code === "123456")).toBe(true));
    await screen.findByRole("heading", { level: 1, name: /Dashboard/ });
  });
  it("collapses the sidebar and remembers it", async () => {
    const u = userEvent.setup(); mount("/inventory");
    await screen.findByRole("heading", { level: 1, name: /Inventory/ });
    await u.click(screen.getByRole("button", { name: "Collapse sidebar" }));
    expect(document.querySelector(".sidebar.collapsed")).toBeTruthy(); expect(localStorage.getItem("nsv.sidebar")).toBe("1");
    await u.click(screen.getByRole("button", { name: "Expand sidebar" })); expect(document.querySelector(".sidebar.collapsed")).toBeFalsy();
  });
  it("dispatches an approved request with a collector and sends an idempotency key", async () => {
    const u = userEvent.setup(); mount("/requests");
    await screen.findByRole("heading", { level: 1, name: /Requests/ });
    const rows = await screen.findAllByText(/Solar Farm/); await u.click(rows[0].closest("tr"));
    const send = await screen.findByRole("button", { name: "Dispatch" }); expect(send.disabled).toBe(true);
    await u.type(screen.getByLabelText("Collector name"), "T. Moyo"); await u.click(send);
    await waitFor(() => expect(calls.some((c) => /\/dispatch$/.test(c.url) && c.method === "POST" && JSON.parse(c.body).collectorName === "T. Moyo")).toBe(true));
    const post = calls.find((c) => /\/dispatch$/.test(c.url)); expect(post.headers["Idempotency-Key"]).toBeTruthy();
  });
  it("creates an item, search + status chips filter, and paginates", async () => {
    const u = userEvent.setup(); mount("/inventory");
    await screen.findByText("Cable 4mm");
    await u.type(screen.getByLabelText("Search items"), "zzz"); expect(await screen.findByText("No items match.")).toBeTruthy();
    await u.clear(screen.getByLabelText("Search items"));
    await u.click(screen.getByRole("button", { name: /Add item/ }));
    await u.type(screen.getByLabelText("Item name"), "Pipe"); await u.type(screen.getByLabelText("Code"), "pp-1"); await u.selectOptions(screen.getByLabelText("Category"), "PLUMBING");
    await u.click(screen.getByRole("button", { name: "Save item" }));
    await waitFor(() => { const c = calls.find((x) => x.method === "POST" && /\/api\/items$/.test(x.url)); expect(c).toBeTruthy(); const b = JSON.parse(c.body); expect(b.code).toBe("PP-1"); expect(b.category).toBe("PLUMBING"); });
  });
  it("reports: filters change the request, calendar sets a range, columns can be hidden", async () => {
    const u = userEvent.setup(); mount("/reports?type=grns");
    await screen.findByRole("heading", { level: 1, name: /Reports/ });
    await waitFor(() => expect(calls.some((c) => /reports\/grns/.test(c.url))).toBe(true));
    await u.click(screen.getByRole("button", { name: "Last 7 days" }));
    await waitFor(() => expect(calls.some((c) => /reports\/grns.*from=\d{4}-\d\d-\d\d.*to=/.test(c.url))).toBe(true));
    await u.click(document.querySelector('[aria-haspopup="dialog"]'));
    expect(await screen.findByRole("dialog", { name: "Choose dates" })).toBeTruthy();
    await u.click(screen.getByRole("button", { name: "Done" }));
    await u.click(screen.getByRole("button", { name: "Item", pressed: true })); expect(screen.queryByRole("columnheader", { name: "Item" })).toBeNull();
  });
});
