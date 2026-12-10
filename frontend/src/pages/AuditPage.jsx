import { useEffect, useRef, useState } from "react";
import { apiFetch, qs, errText } from "../api";
import { PageHeader, Input, Badge, Banner, Pager, Spinner } from "../components/ui";

const SIZE = 15;
const COLORS = { CREATED: "#2a3bb5", APPROVED: "#25b235", CONFIRMED: "#25b235", RESOLVED: "#25b235", DISPATCHED: "#25b235", REJECTED: "#dc2626", DELETED: "#dc2626", DEACTIVATED: "#dc2626", RESET: "#dc2626" };
const colorFor = (a = "") => COLORS[Object.keys(COLORS).find((k) => a.toUpperCase().includes(k))] || "#64748b";
const tone = (a = "") => ({ "#25b235": "ok", "#dc2626": "crit", "#2a3bb5": "info" })[colorFor(a)] || "info";
const dayLabel = (iso) => {
  const d = new Date(iso), t = new Date(); t.setHours(0, 0, 0, 0);
  const diff = Math.round((t - new Date(d.getFullYear(), d.getMonth(), d.getDate())) / 864e5);
  return diff === 0 ? "Today" : diff === 1 ? "Yesterday" : d.toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long", year: "numeric" });
};

export default function AuditPage() {
  const [f, setF] = useState({ entityType: "", action: "", performedBy: "" });
  const [page, setPage] = useState(1);
  const [data, setData] = useState(null);
  const [err, setErr] = useState("");
  const seq = useRef(0);
  useEffect(() => { setPage(1); }, [f]);
  useEffect(() => {
    const n = ++seq.current; setErr("");
    const t = setTimeout(() => apiFetch(`/api/audit-log${qs({ ...f, page: page - 1, size: SIZE })}`).then((d) => n === seq.current && setData(d)).catch((e) => n === seq.current && setErr(errText(e))), 250);
    return () => clearTimeout(t);
  }, [f, page]);
  const set = (k) => (e) => setF({ ...f, [k]: e.target.value });
  const rows = data?.content || [];
  const total = data?.totalElements || 0, pages = Math.max(1, data?.totalPages || 1);
  return (
    <>
      <PageHeader title="Audit trail" sub="Every action in the system, newest first" />
      <div className="toolbar">
        <div style={{ width: 200 }}><Input aria-label="Record type" placeholder="Record type (e.g. USER)" value={f.entityType} onChange={set("entityType")} /></div>
        <div style={{ width: 200 }}><Input aria-label="Action" placeholder="Action (e.g. CREATED)" value={f.action} onChange={set("action")} /></div>
        <div style={{ width: 240 }}><Input aria-label="Performed by" placeholder="Performed by (email)" value={f.performedBy} onChange={set("performedBy")} /></div>
      </div>
      {err && <Banner kind="err">{err}</Banner>}
      {!data && !err && <Spinner />}
      {data && (
        <section className="card table-card" style={{ flex: 1, minHeight: 0 }}>
          <div className="timeline" style={{ overflow: "auto", flex: 1 }}>
            {rows.length === 0 && <p className="muted" style={{ textAlign: "center", padding: 32 }}>No events match.</p>}
            {rows.map((e, i) => {
              const day = dayLabel(e.performedAt);
              return (
                <div key={e.id || i}>
                  {(i === 0 || dayLabel(rows[i - 1].performedAt) !== day) && <div className="tl-day">{day}</div>}
                  <div className="tl-row">
                    <div className="tl-rail"><span className="tl-dot" style={{ background: colorFor(e.action) }} /><span className="tl-line" /></div>
                    <div className="tl-body">
                      <div style={{ color: "var(--ink2)" }}>
                        <b style={{ color: "var(--ink)" }}>{e.performedBy || "System"}</b> {e.description || `${e.action} ${e.entityType || ""}`}
                        <div className="row" style={{ marginTop: 6, gap: 6 }}><Badge tone={tone(e.action)}>{e.action}</Badge>{e.entityType && <Badge tone="info">{e.entityType}</Badge>}{e.oldState && e.newState && <span className="muted" style={{ fontSize: 12 }}>{e.oldState} → {e.newState}</span>}</div>
                      </div>
                      <span className="tl-time">{new Date(e.performedAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span>
                    </div>
                  </div>
                </div>
              );
            })}
          </div>
          <Pager page={page} pages={pages} total={total} from={(page - 1) * SIZE + 1} to={Math.min(page * SIZE, total)} onPage={setPage} />
        </section>
      )}
    </>
  );
}
