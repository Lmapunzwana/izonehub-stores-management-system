import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Download, FileText } from "lucide-react";
import { apiFetch, downloadFile, qs, errText } from "../api";
import { useAppData } from "../context/AppDataContext";
import DateRange from "../components/DateRange";
import ReportDoc from "../components/ReportDoc";
import { PageHeader, Button, Chips, Select, Spinner, Banner, useAction } from "../components/ui";

const TYPES = [
  { value: "current-stock", label: "Current stock" }, { value: "grns", label: "Goods received" }, { value: "supplier-performance", label: "Supplier performance" },
  { value: "discrepancies", label: "Discrepancies" }, { value: "project-consumption", label: "Project consumption" },
];
const STATUS = {
  "current-stock": [{ value: "LOW", label: "At or below reorder level" }],
  grns: ["AWAITING_GRN", "PARTIALLY_RECEIVED", "COMPLETED", "IN_TRANSIT", "DELAYED"].map((v) => ({ value: v, label: v.replace(/_/g, " ").toLowerCase() })),
  "supplier-performance": ["AWAITING_GRN", "PARTIALLY_RECEIVED", "COMPLETED"].map((v) => ({ value: v, label: v.replace(/_/g, " ").toLowerCase() })),
  discrepancies: ["OPEN", "UNDER_INVESTIGATION", "RESOLVED"].map((v) => ({ value: v, label: v.replace(/_/g, " ").toLowerCase() })),
  "project-consumption": ["PENDING_APPROVAL", "APPROVED", "IN_TRANSIT", "COMPLETED", "DISCREPANCY"].map((v) => ({ value: v, label: v.replace(/_/g, " ").toLowerCase() })),
};
const SIZE = 10;
const safe = (v) => { const s = String(v ?? ""); const x = /^[=+\-@\t\r]/.test(s) ? `'${s}` : s; return /[",\n]/.test(x) ? `"${x.replace(/"/g, '""')}"` : x; }; // blocks spreadsheet formula injection

export default function ReportsPage() {
  const { stores, suppliers, projects } = useAppData();
  const [sp] = useSearchParams();
  const [type, setType] = useState(TYPES.some((t) => t.value === sp.get("type")) ? sp.get("type") : "current-stock");
  const [range, setRange] = useState({ from: sp.get("from") || "", to: sp.get("to") || "" });
  const [f, setF] = useState({ storeId: sp.get("storeId") || "", category: "", supplier: "", projectId: "", status: "" });
  const [cats, setCats] = useState([]);
  const [cols, setCols] = useState(null); // null = every column
  const [page, setPage] = useState(1);
  const [doc, setDoc] = useState(null);
  const [err, setErr] = useState("");
  const [loading, setLoading] = useState(true);
  const [history, setHistory] = useState([]);
  const { node, run, busy } = useAction();
  const seq = useRef(0);

  useEffect(() => { apiFetch("/api/items/categories").then((c) => setCats((Array.isArray(c) ? c : []).map((x) => (typeof x === "string" ? x : x.name)))).catch(() => {}); }, []);
  const params = (extra) => ({ from: range.from, to: range.to, ...f, ...extra });
  useEffect(() => { setPage(1); }, [type, range, f]);
  useEffect(() => {
    const n = ++seq.current; setLoading(true); setErr("");
    apiFetch(`/api/reports/${type}${qs(params({ page: page - 1, size: SIZE }))}`)
      .then((d) => { if (n === seq.current) setDoc(d); }).catch((e) => { if (n === seq.current) { setErr(errText(e)); setDoc(null); } }).finally(() => n === seq.current && setLoading(false));
  }, [type, range, f, page]); // eslint-disable-line

  const allCols = doc?.records?.columns || [];
  const visible = cols || allCols.map((c) => c.key);
  const label = TYPES.find((t) => t.value === type).label;
  const stamp = `${label} ${range.from || "last 30 days"}${range.to ? ` to ${range.to}` : ""}`;
  const note = (name, extra) => setHistory((h) => [{ name, extra, at: new Date().toLocaleTimeString() }, ...h].slice(0, 5));

  const server = (format) => run(async () => { await downloadFile(`/api/reports/${type}${qs(params({ format }))}`, `${stamp}.${format}`); note(`${stamp}.${format}`, `${doc?.records?.total ?? "?"} rows · server export`); }, `${format.toUpperCase()} downloaded.`);
  const mine = () => run(async () => {
    const rows = []; let total = 1;
    for (let p = 0; p < 25 && rows.length < total; p++) { const d = await apiFetch(`/api/reports/${type}${qs(params({ page: p, size: 200 }))}`); total = d.records.total; rows.push(...d.records.rows); if (!d.records.rows.length) break; }
    const idx = allCols.map((c, i) => [c, i]).filter(([c]) => visible.includes(c.key));
    const csv = [idx.map(([c]) => safe(c.label)).join(","), ...rows.map((r) => idx.map(([, i]) => safe(r.cells[i])).join(","))].join("\r\n");
    const a = document.createElement("a"); a.href = URL.createObjectURL(new Blob([csv], { type: "text/csv" })); a.download = `${stamp} (selected columns).csv`; a.click(); URL.revokeObjectURL(a.href);
    note(`${stamp} (selected columns).csv`, `${rows.length} rows · ${idx.length} columns`);
    return rows.length;
  }, (n) => `Downloaded ${n} rows with your selected columns.`);

  const sf = (k) => (e) => setF({ ...f, [k]: e.target.value });
  const sec = (t, children) => <div><div className="sec-h">{t}</div>{children}</div>;
  return (
    <>
      <PageHeader title="Reports" sub="Pick a report, set filters, choose columns, then download exactly what you need."
        actions={<><Button busy={busy} icon={Download} onClick={() => server("csv")}>CSV</Button><Button busy={busy} icon={FileText} onClick={() => server("pdf")}>PDF</Button><Button variant="primary" busy={busy} icon={Download} onClick={mine}>Selected columns (CSV)</Button></>} />
      {node}
      <div className="row" style={{ alignItems: "flex-start", gap: 16 }}>
        <section className="card report-filters">
          {sec("Report", <Chips small value={type} onChange={(t) => { setType(t); setCols(null); setF({ ...f, status: "" }); }} options={TYPES} />)}
          {sec("Date range", <DateRange value={range} onChange={setRange} />)}
          {sec("Store", <Select aria-label="Store" value={f.storeId} onChange={sf("storeId")} placeholder="All stores I can see" options={stores.map((s) => ({ value: s.id, label: s.name }))} />)}
          {sec("Category", <Select aria-label="Category" value={f.category} onChange={sf("category")} placeholder="All categories" options={cats.map((c) => ({ value: c, label: c }))} />)}
          {["grns", "supplier-performance"].includes(type) && sec("Supplier", <Select aria-label="Supplier" value={f.supplier} onChange={sf("supplier")} placeholder="All suppliers" options={suppliers.map((s) => ({ value: s.name, label: s.name }))} />)}
          {type === "project-consumption" && sec("Project", <Select aria-label="Project" value={f.projectId} onChange={sf("projectId")} placeholder="All projects" options={projects.map((p) => ({ value: p.id, label: `${p.code} · ${p.name}` }))} />)}
          {sec("Status", <Select aria-label="Status" value={f.status} onChange={sf("status")} placeholder="Any status" options={STATUS[type] || []} />)}
          {allCols.length > 0 && sec("Columns", <Chips small multi value={visible} onChange={(v) => v.length && setCols(v)} options={allCols.map((c) => ({ value: c.key, label: c.label }))} />)}
          {history.length > 0 && sec("Recent downloads", <div className="kv">{history.map((h, i) => <div key={i} style={{ display: "block" }}><div style={{ fontSize: 13, color: "var(--ink)" }}>{h.name}</div><div className="muted" style={{ fontSize: 12 }}>{h.at} · {h.extra}</div></div>)}</div>)}
        </section>
        <div style={{ flex: 1, minWidth: 0, display: "flex", flexDirection: "column", gap: 16 }}>
          {err && <Banner kind="err">{err}</Banner>}
          {loading && !doc && <Spinner />}
          <ReportDoc doc={doc} visibleColumns={visible} server={{ page, size: SIZE, setPage }} />
        </div>
      </div>
    </>
  );
}
