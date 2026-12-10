import { useState } from "react";
import { Plus, FileText, Download } from "lucide-react";
import { apiFetch, downloadFile } from "../api";
import { useAppData } from "../context/AppDataContext";
import { PageHeader, Button, LinkButton, Select, Field, Badge, DataTable, useAction, tone } from "../components/ui";

export default function StockCountsPage() {
  const { stockCounts, stores, defaultStoreId, refreshAll } = useAppData();
  const [selId, setSelId] = useState(null);
  const [storeId, setStoreId] = useState("");
  const [val, setVal] = useState({});
  const { node, run, busy, clear } = useAction();
  const sel = stockCounts.find((c) => c.id === selId);
  const lines = sel?.original?.lines || [];
  const open = sel?.status === "Counting";
  const phys = (l) => (val[l.id] !== undefined ? val[l.id] : l.physicalQuantity ?? "");
  const variance = (l) => (phys(l) === "" ? null : Number(phys(l)) - Number(l.systemQuantitySnapshot));

  const start = () => run(async () => { const c = await apiFetch("/api/stock-counts", { method: "POST", body: { storeId: storeId || defaultStoreId } }); await refreshAll(); setSelId(c.id); }, "Count started. Enter what you physically counted.");
  const save = () => run(async () => {
    for (const l of lines) if (val[l.id] !== undefined && val[l.id] !== "") await apiFetch(`/api/stock-counts/${sel.id}/lines/${l.id}`, { method: "PUT", body: { physicalQuantity: Number(val[l.id]) } });
    await refreshAll(); setVal({});
  }, "Counts saved.");
  const adjust = () => run(async () => {
    const out = [];
    for (const l of lines) {
      const p = l.physicalQuantity; if (p == null || Number(p) === Number(l.systemQuantitySnapshot)) continue;
      out.push(await apiFetch(`/api/stock-counts/${sel.id}/lines/${l.id}/adjustment`, { method: "POST", body: { notes: "Stock count variance" } }));
    }
    await refreshAll(); return out;
  }, (out) => !out.length ? "No variances to adjust." : out.some((a) => a.status === "PENDING_COUNTERSIGNATURE") ? "Adjustments raised. Some need a countersignature before stock changes." : "Adjustments applied to stock.");
  const recount = (l) => run(async () => { await apiFetch(`/api/stock-counts/${sel.id}/lines/${l.id}/recount`, { method: "POST" }); await refreshAll(); }, "Recount requested for that line.");

  const cols = [{ key: "countNo", label: "Count" }, { key: "scope", label: "Store" }, { key: "date", label: "Started" }, { key: "n", label: "Lines", right: true, render: (c) => c.original.lines?.length ?? 0 }, { key: "status", label: "Status", render: (c) => <Badge tone={tone(c.status)}>{c.status}</Badge> }];
  const lcols = [
    { key: "item", label: "Item", render: (l) => `${l.item?.code} · ${l.item?.name}` }, { key: "sys", label: "System", right: true, render: (l) => l.systemQuantitySnapshot },
    { key: "p", label: "Physical", right: true, render: (l) => open ? <input className="input" style={{ width: 100, height: 36 }} type="number" min="0" aria-label={`Physical ${l.item?.name}`} value={phys(l)} onChange={(e) => setVal({ ...val, [l.id]: e.target.value })} /> : l.physicalQuantity ?? "—" },
    { key: "v", label: "Variance", right: true, render: (l) => { const v = variance(l); return v == null ? "—" : <Badge tone={v === 0 ? "ok" : "crit"}>{v > 0 ? `+${v}` : v}</Badge>; } },
    { key: "a", label: "", render: (l) => open && <Button size="sm" onClick={() => recount(l)}>Recount</Button> },
  ];
  return (
    <>
      <PageHeader title="Stock counts" sub="Count sheets, recounts and adjustments"
        actions={<><LinkButton to="/reports?type=current-stock" icon={FileText}>Stock report</LinkButton>
          <div style={{ width: 200 }}><Select aria-label="Store to count" value={storeId || defaultStoreId || ""} onChange={(e) => setStoreId(e.target.value)} options={stores.filter((s) => s.active !== false).map((s) => ({ value: s.id, label: s.name }))} /></div>
          <Button variant="primary" icon={Plus} busy={busy} onClick={start}>New count</Button></>} />
      {node}
      <DataTable columns={cols} rows={stockCounts} selectedKey={selId} onRowClick={(c) => { setSelId(c.id); setVal({}); clear(); }} pageSize={5} empty="No counts yet." />
      {sel && (
        <section className="card" style={{ padding: 0 }}>
          <div className="row" style={{ justifyContent: "space-between", padding: 20 }}>
            <b>Count sheet · {sel.countNo} · {sel.scope}</b>
            <div className="row">
              <Button icon={Download} size="sm" onClick={() => run(() => downloadFile(`/api/stock-counts/${sel.id}/full-audit-pdf`, `count-audit-${sel.countNo}.pdf`), "Audit PDF downloaded.")}>Audit report (PDF)</Button>
              {open && <><Button size="sm" busy={busy} onClick={save}>Save counts</Button><Button variant="primary" size="sm" busy={busy} onClick={adjust}>Raise adjustments</Button></>}
            </div>
          </div>
          <DataTable columns={lcols} rows={lines} pageSize={8} empty="No lines in this count." />
        </section>
      )}
    </>
  );
}
