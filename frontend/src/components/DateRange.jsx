import { useState, useRef, useEffect } from "react";
import { Calendar, ChevronLeft, ChevronRight } from "lucide-react";
import { Button, Chips } from "./ui";

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
export const iso = (d) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
const parse = (s) => (s ? new Date(`${s}T00:00:00`) : null);
export const fmt = (s) => { const d = parse(s); return d ? `${d.getDate()} ${MONTHS[d.getMonth()]} ${d.getFullYear()}` : ""; };

/** value = {from, to} as YYYY-MM-DD strings (empty = open). Matches the API's from/to parameters. */
export default function DateRange({ value, onChange }) {
  const [open, setOpen] = useState(false);
  const [cursor, setCursor] = useState(() => { const d = parse(value.from) || new Date(); return new Date(d.getFullYear(), d.getMonth(), 1); });
  const ref = useRef(null);
  useEffect(() => {
    const h = (e) => { if (open && ref.current && !ref.current.contains(e.target)) setOpen(false); };
    const k = (e) => { if (e.key === "Escape") setOpen(false); };
    document.addEventListener("mousedown", h); document.addEventListener("keydown", k);
    return () => { document.removeEventListener("mousedown", h); document.removeEventListener("keydown", k); };
  }, [open]);

  const today = new Date(); today.setHours(0, 0, 0, 0);
  const day = (n) => { const d = new Date(today); d.setDate(d.getDate() + n); return iso(d); };
  const presets = [
    { value: "7", label: "Last 7 days", r: { from: day(-6), to: iso(today) } },
    { value: "30", label: "Last 30 days", r: { from: day(-29), to: iso(today) } },
    { value: "m", label: "This month", r: { from: iso(new Date(today.getFullYear(), today.getMonth(), 1)), to: iso(today) } },
    { value: "lm", label: "Last month", r: { from: iso(new Date(today.getFullYear(), today.getMonth() - 1, 1)), to: iso(new Date(today.getFullYear(), today.getMonth(), 0)) } },
    { value: "all", label: "Default period", r: { from: "", to: "" } },
  ];
  const active = presets.find((p) => p.r.from === value.from && p.r.to === value.to)?.value;

  const y = cursor.getFullYear(), m = cursor.getMonth();
  const lead = (new Date(y, m, 1).getDay() + 6) % 7, dim = new Date(y, m + 1, 0).getDate();
  const pick = (s) => {
    if (!value.from || value.to) onChange({ from: s, to: "" });
    else if (s < value.from) onChange({ from: s, to: value.from });
    else onChange({ from: value.from, to: s });
  };
  const label = value.from ? `${fmt(value.from)}${value.to && value.to !== value.from ? ` – ${fmt(value.to)}` : ""}` : "Default period (last 30 days)";
  return (
    <div ref={ref} style={{ position: "relative" }}>
      <Button icon={Calendar} className="block" style={{ justifyContent: "flex-start" }} onClick={() => setOpen(!open)} aria-haspopup="dialog" aria-expanded={open}>{label}</Button>
      <div style={{ marginTop: 8 }}><Chips small options={presets.map(({ value: v, label: l }) => ({ value: v, label: l }))} value={active} onChange={(v) => onChange(presets.find((p) => p.value === v).r)} /></div>
      {open && (
        <div className="cal-pop" role="dialog" aria-label="Choose dates">
          <div className="row" style={{ justifyContent: "space-between", marginBottom: 10 }}>
            <Button size="sm" aria-label="Previous month" onClick={() => setCursor(new Date(y, m - 1, 1))}><ChevronLeft size={14} /></Button>
            <b>{MONTHS[m]} {y}</b>
            <Button size="sm" aria-label="Next month" onClick={() => setCursor(new Date(y, m + 1, 1))}><ChevronRight size={14} /></Button>
          </div>
          <div className="cal-grid" aria-hidden="true">{["Mo", "Tu", "We", "Th", "Fr", "Sa", "Su"].map((d) => <span key={d} className="cal-wd">{d}</span>)}</div>
          <div className="cal-grid">
            {Array.from({ length: lead }, (_, i) => <span key={`b${i}`} />)}
            {Array.from({ length: dim }, (_, i) => {
              const s = iso(new Date(y, m, i + 1));
              const end = s === value.from || s === value.to, inr = value.from && value.to && s > value.from && s < value.to;
              return <button key={s} className={`cal-d ${end ? "end" : inr ? "in" : ""} ${s === iso(today) && !end ? "today" : ""}`} onClick={() => pick(s)} aria-pressed={end}>{i + 1}</button>;
            })}
          </div>
          <div className="row" style={{ justifyContent: "space-between", marginTop: 12 }}>
            <span className="muted" style={{ fontSize: 13 }}>{value.from ? (value.to ? "Range set" : "Pick an end date") : "Pick a start date"}</span>
            <Button variant="primary" size="sm" onClick={() => setOpen(false)}>Done</Button>
          </div>
        </div>
      )}
    </div>
  );
}
