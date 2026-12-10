import { useState, useEffect, useMemo, useCallback } from "react";
import { Link } from "react-router-dom";
import { ChevronLeft, ChevronRight } from "lucide-react";
import { errText } from "../api";

export function Button({ variant, size, icon: Icon, busy, children, className = "", ...p }) {
  return (
    <button className={`btn ${variant || ""} ${size || ""} ${className}`} disabled={busy || p.disabled} {...p}>
      {Icon && <Icon size={16} aria-hidden="true" />}
      {busy ? "Working…" : children}
    </button>
  );
}
export function LinkButton({ to, variant, size, icon: Icon, children, ...p }) {
  return (
    <Link to={to} className={`btn ${variant || ""} ${size || ""}`} {...p}>
      {Icon && <Icon size={16} aria-hidden="true" />}
      {children}
    </Link>
  );
}
export const Badge = ({ tone = "info", children }) => <span className={`badge ${tone}`}>{children}</span>;
export const Banner = ({ kind = "ok", children }) => <div role={kind === "err" ? "alert" : "status"} className={`banner ${kind}`}>{children}</div>;
export const Spinner = () => <div className="spinner" role="progressbar" aria-label="Loading" />;

export function PageHeader({ title, sub, actions }) {
  return (
    <div className="page-h">
      <div><h1>{title}</h1>{sub && <p>{sub}</p>}</div>
      {actions && <div className="page-actions">{actions}</div>}
    </div>
  );
}

export function Field({ label, hint, children, htmlFor }) {
  return (
    <div className="field">
      {label && <label htmlFor={htmlFor}>{label}</label>}
      {children}
      {hint && <span className="hint">{hint}</span>}
    </div>
  );
}
export const Input = (p) => <input className="input" {...p} />;
export function Select({ options, placeholder, ...p }) {
  return (
    <select className="select" {...p}>
      {placeholder !== undefined && <option value="">{placeholder}</option>}
      {options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
    </select>
  );
}

export function Chips({ options, value, onChange, multi, small }) {
  const on = (v) => (multi ? value.includes(v) : value === v);
  const click = (v) => onChange(multi ? (value.includes(v) ? value.filter((x) => x !== v) : [...value, v]) : v);
  return (
    <div className="chips" role="group">
      {options.map((o) => (
        <button key={String(o.value)} type="button" className={`chip ${small ? "sm" : ""} ${on(o.value) ? "on" : ""}`} aria-pressed={on(o.value)} onClick={() => click(o.value)}>{o.label}</button>
      ))}
    </div>
  );
}

export function Tabs({ tabs, value, onChange }) {
  return (
    <div className="tabs" role="tablist">
      {tabs.map((t) => <button key={t.value} role="tab" aria-selected={value === t.value} className={`tab ${value === t.value ? "on" : ""}`} onClick={() => onChange(t.value)}>{t.label}</button>)}
    </div>
  );
}

export function Pager({ page, pages, total, from, to, onPage }) {
  const nums = Array.from({ length: pages }, (_, i) => i + 1).filter((n) => n === 1 || n === pages || Math.abs(n - page) <= 1);
  return (
    <div className="pager">
      <span>Showing {total ? from : 0}–{to} of {total}</span>
      <div className="pager-btns">
        <button className="pg" disabled={page <= 1} onClick={() => onPage(page - 1)} aria-label="Previous page"><ChevronLeft size={14} /></button>
        {nums.map((n, i) => (
          <span key={n} style={{ display: "contents" }}>
            {i > 0 && n - nums[i - 1] > 1 && <span className="muted" style={{ alignSelf: "center" }}>…</span>}
            <button className={`pg ${n === page ? "on" : ""}`} aria-current={n === page ? "page" : undefined} onClick={() => onPage(n)}>{n}</button>
          </span>
        ))}
        <button className="pg" disabled={page >= pages} onClick={() => onPage(page + 1)} aria-label="Next page"><ChevronRight size={14} /></button>
      </div>
    </div>
  );
}

/** Client-side paging for lists the API already returns in full. */
export function usePaged(rows, size = 8) {
  const [page, setPage] = useState(1);
  const pages = Math.max(1, Math.ceil(rows.length / size));
  useEffect(() => { if (page > pages) setPage(pages); }, [page, pages]);
  const p = Math.min(page, pages);
  const slice = useMemo(() => rows.slice((p - 1) * size, p * size), [rows, p, size]);
  return { slice, page: p, pages, setPage, total: rows.length, from: (p - 1) * size + 1, to: Math.min(p * size, rows.length) };
}

/** columns: [{key,label,render?,right?}]. Pages itself unless `server` paging props are given. */
export function DataTable({ columns, rows, rowKey = (r) => r.id, onRowClick, selectedKey, pageSize = 8, empty = "Nothing to show yet.", server }) {
  const local = usePaged(rows, pageSize);
  const pg = server || local;
  const body = server ? rows : local.slice;
  return (
    <section className="card table-card" style={{ flex: 1, minHeight: 0 }}>
      <div style={{ overflow: "auto" }}>
        <table>
          <thead><tr>{columns.map((c) => <th key={c.key} className={c.right ? "r" : ""}>{c.label}</th>)}</tr></thead>
          <tbody>
            {body.length === 0 && <tr><td className="empty" colSpan={columns.length}>{empty}</td></tr>}
            {body.map((r, i) => (
              <tr key={rowKey(r) ?? i} className={`${onRowClick ? "click" : ""} ${selectedKey != null && selectedKey === rowKey(r) ? "sel" : ""}`} onClick={onRowClick ? () => onRowClick(r) : undefined}>
                {columns.map((c) => <td key={c.key} className={c.right ? "r" : ""}>{c.render ? c.render(r) : r[c.key]}</td>)}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <Pager page={pg.page} pages={pg.pages} total={pg.total} from={pg.from} to={pg.to} onPage={pg.setPage} />
    </section>
  );
}

export function Panel({ title, children }) {
  return <aside className="panel" aria-label={title}><h2>{title}</h2>{children}</aside>;
}
export function Split({ children, panel }) {
  return <div className="split"><div className="left">{children}</div>{panel}</div>;
}
export function Kv({ rows }) {
  return <div className="kv">{rows.filter(Boolean).map(([k, v]) => <div key={k}><span>{k}</span><span>{v}</span></div>)}</div>;
}
export function Steps({ names, current }) {
  return (
    <div className="steps">
      {names.map((n, i) => <div key={n} className="step"><span className={`dot ${i <= current ? "done" : ""}`} />{n}</div>)}
    </div>
  );
}
export function Kpi({ label, value, detail, status, icon: Icon }) {
  return (
    <div className={`card kpi ${status || ""}`}>
      <div className="l">{Icon && <Icon size={16} aria-hidden="true" />}{label}</div>
      <div className="v">{value}</div>
      {detail && <div className="d">{detail}</div>}
    </div>
  );
}

/** One banner for success and failure of an action. Usage: const {node, run} = useAction(); run(() => api(), "Saved"). */
export function useAction() {
  const [state, setState] = useState(null);
  const [busy, setBusy] = useState(false);
  const run = useCallback(async (fn, okMsg) => {
    setBusy(true); setState(null);
    try {
      const out = await fn();
      if (okMsg) setState({ kind: "ok", text: typeof okMsg === "function" ? okMsg(out) : okMsg });
      return { ok: true, out };
    } catch (e) {
      setState({ kind: "err", text: errText(e) });
      return { ok: false };
    } finally { setBusy(false); }
  }, []);
  const node = state ? <Banner kind={state.kind}>{state.text}</Banner> : null;
  return { node, run, busy, clear: () => setState(null) };
}

export const tone = (s = "") => {
  const x = String(s).toUpperCase();
  if (/(COMPLETED|RECEIVED|CONFIRMED|APPROVED|ACTIVE|RESOLVED|POSTED|IN STOCK|OK)/.test(x) && !/DISCREPANCY|AWAITING/.test(x)) return "ok";
  if (/(REJECT|DISCREPANCY|OPEN|CRITICAL|LOW|INACTIVE|CLOSED)/.test(x)) return /CLOSED/.test(x) ? "info" : "crit";
  if (/(PENDING|AWAITING|TRANSIT|COUNTING|INVESTIGATION|INVITED)/.test(x)) return "warn";
  return "info";
};
