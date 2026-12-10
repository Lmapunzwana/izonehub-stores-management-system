import { useMemo, useState } from "react";
import { Plus, FileText, Trash2 } from "lucide-react";
import { apiFetch } from "../api";
import { useAppData } from "../context/AppDataContext";
import { PageHeader, Button, LinkButton, Tabs, Input, Select, Field, Badge, DataTable, Split, Panel, Kv, useAction, tone } from "../components/ui";

const source = (d) => d.grn ? `GRN ${d.grn.referenceNumber || d.grn.id?.slice(0, 8).toUpperCase()}` : d.receipt ? `Dispatch · ${d.receipt.materialRequest?.sourceStore?.name || "transit"}` : d.stockReturn ? `Return RT-${d.stockReturn.id.slice(0, 8).toUpperCase()}` : d.stockCount ? `Count SC-${d.stockCount.id?.slice(0, 8).toUpperCase()}` : "—";
const label = (s = "") => s.replace(/_/g, " ").toLowerCase().replace(/^./, (c) => c.toUpperCase());

export default function ReturnsPage() {
  const { returnsList, discrepancies, stores, items, defaultStoreId, refreshAll } = useAppData();
  const [tab, setTab] = useState("returns");
  const [selId, setSelId] = useState(null);
  const [mode, setMode] = useState("view");
  const [form, setForm] = useState({ storeId: "", lines: [{ itemId: "", qty: "", condition: "SERVICEABLE" }] });
  const [got, setGot] = useState({});
  const [notes, setNotes] = useState("");
  const { node, run, busy, clear } = useAction();

  const ret = returnsList.find((r) => r.id === selId), dsc = discrepancies.find((d) => d.id === selId);
  const dRows = useMemo(() => discrepancies.map((d) => ({ ...d, src: source(d), itemName: d.item?.name || d.lines?.[0]?.item?.name || "—" })), [discrepancies]);
  const setLine = (i, k, v) => setForm({ ...form, lines: form.lines.map((l, j) => (j === i ? { ...l, [k]: v } : l)) });

  const create = (e) => { e.preventDefault(); return run(async () => {
    await apiFetch("/api/returns", { method: "POST", body: { storeId: form.storeId || defaultStoreId, lines: form.lines.filter((l) => l.itemId).map((l) => ({ itemId: l.itemId, quantity: Number(l.qty), condition: l.condition })) } });
    await refreshAll(); setMode("view");
  }, "Return created. It now waits for Central to confirm."); };
  const confirm = () => run(async () => { await apiFetch(`/api/returns/${ret.id}/confirm`, { method: "POST", body: { lines: (ret.original.lines || []).map((l) => ({ itemId: l.item?.id, receivedQuantity: Number(got[l.item?.id] ?? l.quantity) })) } }); await refreshAll(); setGot({}); }, "Return confirmed and received into stock.");
  const resolve = (recovered) => run(async () => { await apiFetch(`/api/discrepancies/${dsc.id}/resolve`, { method: "POST", body: { resolutionNotes: notes.trim(), recovered } }); await refreshAll(); setNotes(""); }, recovered ? "Resolved: stock recovered." : "Resolved: written off.");

  const rCols = [{ key: "returnNo", label: "Return" }, { key: "project", label: "From" }, { key: "n", label: "Items", right: true, render: (r) => r.original?.lines?.length ?? "—" }, { key: "status", label: "Status", render: (r) => <Badge tone={tone(r.status)}>{r.status}</Badge> }];
  const dCols = [{ key: "id", label: "Reference", render: (d) => `DSC-${d.id.slice(0, 8).toUpperCase()}` }, { key: "src", label: "Source" }, { key: "itemName", label: "Item" }, { key: "dispatchedQuantity", label: "Expected", right: true }, { key: "receivedQuantity", label: "Received", right: true }, { key: "status", label: "Status", render: (d) => <Badge tone={tone(d.status)}>{label(d.status)}</Badge> }];

  const panel = tab === "returns" ? (mode === "new" ? (
    <Panel title="New return">
      <form className="kv" style={{ gap: 14 }} onSubmit={create}>{node}
        <Field label="Returning from" htmlFor="s"><Select id="s" value={form.storeId || defaultStoreId || ""} onChange={(e) => setForm({ ...form, storeId: e.target.value })} options={stores.filter((s) => s.active !== false).map((s) => ({ value: s.id, label: s.name }))} /></Field>
        {form.lines.map((l, i) => (
          <div key={i} className="row">
            <Select aria-label="Item" value={l.itemId} onChange={(e) => setLine(i, "itemId", e.target.value)} placeholder="Item…" options={items.map((it) => ({ value: it.id, label: `${it.code} · ${it.name}` }))} />
            <div style={{ width: 80 }}><Input aria-label="Quantity" type="number" min="1" placeholder="Qty" value={l.qty} onChange={(e) => setLine(i, "qty", e.target.value)} /></div>
            {form.lines.length > 1 && <Button type="button" size="sm" aria-label="Remove line" icon={Trash2} onClick={() => setForm({ ...form, lines: form.lines.filter((_, j) => j !== i) })} />}
          </div>
        ))}
        <Button type="button" size="sm" icon={Plus} onClick={() => setForm({ ...form, lines: [...form.lines, { itemId: "", qty: "", condition: "SERVICEABLE" }] })}>Add item</Button>
        <div className="row"><Button variant="primary" type="submit" busy={busy}>Create return</Button><Button type="button" onClick={() => setMode("view")}>Cancel</Button></div>
      </form>
    </Panel>
  ) : ret ? (
    <Panel title={ret.returnNo}>{node}
      <Kv rows={[["From", ret.project], ["Status", ret.status]]} />
      <div className="kv">{(ret.original.lines || []).map((l) => <div key={l.item?.id}><span>{l.item?.name}</span><span>{l.quantity}</span></div>)}</div>
      {ret.status === "Awaiting Confirmation" && <>
        <b>Quantity received at Central</b>
        {(ret.original.lines || []).map((l) => <div key={l.item?.id} className="row" style={{ justifyContent: "space-between" }}><span style={{ fontSize: 13 }}>{l.item?.name}</span><div style={{ width: 100 }}><Input aria-label={`Received ${l.item?.name}`} type="number" min="0" value={got[l.item?.id] ?? l.quantity} onChange={(e) => setGot({ ...got, [l.item?.id]: e.target.value })} /></div></div>)}
        <Button variant="primary" busy={busy} onClick={confirm}>Confirm return</Button></>}
    </Panel>
  ) : <Panel title="Details"><p className="muted">Select a return to confirm what arrived.</p></Panel>)
  : dsc ? (
    <Panel title={`DSC-${dsc.id.slice(0, 8).toUpperCase()}`}>{node}
      <Kv rows={[["Source", source(dsc)], ["Item", dsc.item?.name || "—"], ["Expected", dsc.dispatchedQuantity], ["Received", dsc.receivedQuantity], ["Frozen", dsc.frozenQuantity], ["Status", label(dsc.status)]]} />
      {dsc.status === "RESOLVED" ? <p className="muted">{dsc.recovered ? "Stock recovered." : "Written off."} {dsc.resolutionNotes}</p> : <>
        <Field label="Resolution notes" htmlFor="n" hint="Required to write off."><Input id="n" value={notes} onChange={(e) => setNotes(e.target.value)} /></Field>
        <Button variant="primary" busy={busy} onClick={() => resolve(true)}>Stock recovered</Button>
        <Button busy={busy} disabled={!notes.trim()} onClick={() => resolve(false)}>Write off</Button></>}
    </Panel>
  ) : <Panel title="Details"><p className="muted">Select a discrepancy to resolve it.</p></Panel>;

  return (
    <Split panel={panel}>
      <PageHeader title="Returns & discrepancies" sub="Returns to Central and stock differences, resolved in one place"
        actions={<><LinkButton to="/reports?type=discrepancies" icon={FileText}>Discrepancy report</LinkButton>{tab === "returns" && <Button variant="primary" icon={Plus} onClick={() => { clear(); setMode("new"); }}>New return</Button>}</>} />
      <Tabs value={tab} onChange={(t) => { setTab(t); setSelId(null); setMode("view"); clear(); }} tabs={[{ value: "returns", label: "Returns" }, { value: "disc", label: "Discrepancies" }]} />
      {tab === "returns" ? <DataTable columns={rCols} rows={returnsList} selectedKey={selId} onRowClick={(r) => { setSelId(r.id); setMode("view"); clear(); }} empty="No returns." />
        : <DataTable columns={dCols} rows={dRows} selectedKey={selId} onRowClick={(d) => { setSelId(d.id); clear(); }} empty="No discrepancies." />}
    </Split>
  );
}
