import { useNavigate } from "react-router-dom";
import { FileText, Download } from "lucide-react";
import { Badge, Button, Kpi, DataTable, useAction } from "./ui";
import { downloadFile } from "../api";

const SEV = { critical: "crit", warn: "warn", info: "info", ok: "ok" };
const ROUTES = [["/api/discrepancies", "/returns"], ["/api/expected-receipts", "/receiving"], ["/api/material-requests", "/requests"], ["/api/stock-counts", "/stock-counts"], ["/api/stock-adjustments", "/stock-counts"], ["/api/projects", "/projects"], ["/api/stores", "/stores"]];
export const appRoute = (href = "") => (ROUTES.find(([p]) => href.startsWith(p)) || [])[1];
const fmtVal = (k) => `${Number(k.value).toLocaleString()}${k.unit === "%" ? "%" : ""}`;
const delta = (k) => (k.previous == null || k.previous === 0 ? null : `${k.value >= k.previous ? "▲" : "▼"} ${Math.abs(Math.round(((k.value - k.previous) / k.previous) * 100))}% vs previous period`);

function Bars({ s }) {
  const pts = s.series?.[0]?.points || [];
  const max = Math.max(1, ...pts.map((p) => p.value));
  if (!pts.length) return <p className="muted">No data in this period.</p>;
  return <div className="bars">{pts.map((p, i) => <div className="bar-row" key={p.label}><span className="lab" title={p.label}>{p.label}</span><span className="bar-track"><span className={`bar-fill ${i % 2 ? "g" : ""}`} style={{ width: `${(p.value / max) * 100}%`, display: "block" }} /></span><span>{Number(p.value).toLocaleString()}</span></div>)}</div>;
}
function Line({ s }) {
  const W = 460, H = 130, P = 6, all = (s.series || []).flatMap((x) => x.points);
  const max = Math.max(1, ...all.map((p) => p.value)), n = Math.max(1, (s.series?.[0]?.points.length || 1) - 1);
  const col = ["#2a3bb5", "#25b235", "#b45309"];
  if (!all.length) return <p className="muted">No data in this period.</p>;
  return (
    <div>
      <svg viewBox={`0 0 ${W} ${H}`} width="100%" role="img" aria-label={s.title}>
        {s.series.map((x, si) => <polyline key={x.name} fill="none" stroke={col[si % 3]} strokeWidth="2.5" points={x.points.map((p, i) => `${P + (i / n) * (W - 2 * P)},${H - P - (p.value / max) * (H - 2 * P)}`).join(" ")} />)}
      </svg>
      <div className="row" style={{ gap: 16, fontSize: 12 }}>{s.series.map((x, i) => <span key={x.name}><span style={{ display: "inline-block", width: 10, height: 10, borderRadius: 5, background: col[i % 3], marginRight: 6 }} />{x.name}</span>)}</div>
    </div>
  );
}

// server = {page (1-based), size, setPage}; the document says how many records exist in total.
const pageInfo = (s, total) => { const pages = Math.max(1, Math.ceil(total / s.size)); return { page: s.page, pages, total, from: (s.page - 1) * s.size + 1, to: Math.min(s.page * s.size, total), setPage: s.setPage }; };

/** Renders any four-layer document (docs/REPORT_STANDARD.md): Summary, Analysis, Underlying records, Actions. */
export default function ReportDoc({ doc, visibleColumns, server, onOpenRow }) {
  const navigate = useNavigate();
  const { node, run, busy } = useAction();
  if (!doc) return null;
  const cols = (doc.records?.columns || []).map((c, i) => ({ ...c, i })).filter((c) => !visibleColumns || visibleColumns.includes(c.key));
  const rows = (doc.records?.rows || []).map((r, i) => ({ ...r, id: `${server?.page ?? 0}-${i}` }));
  const act = (a) => {
    if (a.kind === "export") return run(() => downloadFile(a.href, `${doc.kind}.${/format=(\w+)/.exec(a.href)?.[1] || "csv"}`), "Download started.");
    const r = appRoute(a.href); if (r) navigate(r);
  };
  return (
    <>
      {node}
      <div className="grid g4">{(doc.summary?.kpis || []).slice(0, 8).map((k) => <Kpi key={k.key} label={k.label} value={fmtVal(k)} detail={delta(k)} status={k.status === "info" ? "" : k.status} />)}</div>
      {(doc.summary?.findings || []).length > 0 && (
        <section className="card"><div className="card-title">Findings</div>
          {doc.summary.findings.map((f, i) => <div className="finding" key={i}><Badge tone={SEV[f.severity] || "info"}>{f.severity}</Badge><span>{f.text}</span></div>)}
        </section>
      )}
      {(doc.analysis || []).length > 0 && (
        <div className="grid g2">
          {doc.analysis.map((s) => (
            <section className="card" key={s.key}><div className="card-title">{s.title}</div>
              {s.kind === "bar" && <Bars s={s} />}
              {s.kind === "line" && <Line s={s} />}
              {s.kind === "table" && <DataTable columns={(s.columns || []).map((c, i) => ({ key: c.key, label: c.label, right: c.right, render: (r) => r.cells[i] }))} rows={(s.rows || []).map((r, i) => ({ ...r, id: i }))} pageSize={5} />}
              <p className="muted" style={{ marginTop: 10, fontSize: 13 }}>{s.explanation}</p>
            </section>
          ))}
        </div>
      )}
      <DataTable
        columns={cols.map((c) => ({ key: c.key, label: c.label, right: c.right, render: (r) => r.cells[c.i] }))}
        rows={rows} onRowClick={onOpenRow} empty="No records match." server={server && pageInfo(server, doc.records.total)}
      />
      {(doc.actions || []).length > 0 && (
        <div className="row" style={{ flexWrap: "wrap" }}>
          {doc.actions.map((a) => <Button key={a.key} busy={busy} icon={a.kind === "export" ? Download : FileText} variant={a.kind === "command" ? "primary" : ""} onClick={() => act(a)}>{a.label}</Button>)}
        </div>
      )}
    </>
  );
}
