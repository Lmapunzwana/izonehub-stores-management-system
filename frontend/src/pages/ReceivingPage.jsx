import { useMemo, useState } from "react";
import { Plus, FileText, Download } from "lucide-react";
import { downloadFile } from "../api";
import { useAppData } from "../context/AppDataContext";
import { apiFetch } from "../api";
import { PageHeader, Button, LinkButton, Tabs, Input, Select, Field, Badge, DataTable, Split, Panel, Kv, Steps, useAction, tone } from "../components/ui";

// backend ExpectedReceiptStatus -> next manual step (COMPLETED / PARTIALLY_RECEIVED only come from Confirm GRN)
const NEXT = { DRAFT: "SUBMITTED", SUBMITTED: "SUPPLIER_CONFIRMED", SUPPLIER_CONFIRMED: "IN_TRANSIT", IN_TRANSIT: "AWAITING_GRN", DELAYED: "AWAITING_GRN" };
const PATH = ["Submitted", "In transit", "Awaiting GRN", "Confirmed"];
const STEP = { DRAFT: -1, SUBMITTED: 0, SUPPLIER_CONFIRMED: 0, IN_TRANSIT: 1, DELAYED: 1, AWAITING_GRN: 2, PARTIALLY_RECEIVED: 3, COMPLETED: 3 };
const label = (s) => s.replace(/_/g, " ").toLowerCase().replace(/^./, (c) => c.toUpperCase());
const DONE = ["COMPLETED", "PARTIALLY_RECEIVED"];

export default function ReceivingPage() {
  const { expectedReceipts, suppliers, stores, items, defaultStoreId, refreshAll } = useAppData();
  const [tab, setTab] = useState("open");
  const [selId, setSelId] = useState(null);
  const [mode, setMode] = useState("view");
  const [form, setForm] = useState({ supplier: "", date: "", storeId: "", itemId: "", qty: "" });
  const [got, setGot] = useState({});
  const { node, run, busy, clear } = useAction();

  const rows = useMemo(() => expectedReceipts.filter((r) => (tab === "done" ? DONE.includes(r.backendStatus) : !DONE.includes(r.backendStatus))), [expectedReceipts, tab]);
  const sel = expectedReceipts.find((r) => r.id === selId);
  const lines = sel?.original?.lines || [];
  const set = (k) => (e) => setForm({ ...form, [k]: e.target.value });
  const after = async () => { await refreshAll(); };

  const create = (e) => { e.preventDefault(); return run(async () => {
    await apiFetch("/api/expected-receipts", { method: "POST", body: { storeId: form.storeId || defaultStoreId, supplierName: form.supplier, expectedDate: form.date, lines: [{ itemId: form.itemId, expectedQuantity: Number(form.qty) }] } });
    await after(); setMode("view"); setForm({ supplier: "", date: "", storeId: "", itemId: "", qty: "" });
  }, "Expected receipt created."); };
  const advance = () => run(async () => { await apiFetch(`/api/expected-receipts/${sel.id}/status`, { method: "PATCH", body: { status: NEXT[sel.backendStatus] } }); await after(); }, `Moved to ${label(NEXT[sel.backendStatus])}.`);
  const confirm = () => run(async () => {
    const body = { lines: lines.map((l) => ({ lineId: l.id, receivedQuantity: Number(got[l.id] ?? l.expectedQuantity), condition: got[`c${l.id}`] || "GOOD" })) };
    await apiFetch(`/api/expected-receipts/${sel.id}/confirm`, { method: "POST", body }); await after(); setGot({});
  }, "Goods received. Any difference was logged as a discrepancy.");

  const cols = [
    { key: "receiptNo", label: "Receipt" }, { key: "supplier", label: "Supplier" }, { key: "eta", label: "Expected" },
    { key: "n", label: "Lines", right: true, render: (r) => r.original?.lines?.length ?? "—" },
    { key: "s", label: "Status", render: (r) => <Badge tone={tone(r.backendStatus === "AWAITING_GRN" ? "awaiting" : r.backendStatus)}>{label(r.backendStatus)}</Badge> },
  ];

  const panel = mode === "new" ? (
    <Panel title="New expected receipt">
      <form className="kv" style={{ gap: 14 }} onSubmit={create}>{node}
        <Field label="Supplier" htmlFor="s"><Select id="s" required value={form.supplier} onChange={set("supplier")} placeholder="Choose…" options={suppliers.map((s) => ({ value: s.name, label: s.name }))} /></Field>
        <Field label="Expected date" htmlFor="d"><Input id="d" type="date" required value={form.date} onChange={set("date")} /></Field>
        <Field label="Receiving store" htmlFor="st"><Select id="st" value={form.storeId || defaultStoreId || ""} onChange={set("storeId")} options={stores.filter((s) => s.active !== false).map((s) => ({ value: s.id, label: s.name }))} /></Field>
        <Field label="Item" htmlFor="i"><Select id="i" required value={form.itemId} onChange={set("itemId")} placeholder="Choose…" options={items.map((i) => ({ value: i.id, label: `${i.code} · ${i.name}` }))} /></Field>
        <Field label="Quantity" htmlFor="q"><Input id="q" type="number" min="1" required value={form.qty} onChange={set("qty")} /></Field>
        <div className="row"><Button variant="primary" type="submit" busy={busy}>Create</Button><Button type="button" onClick={() => setMode("view")}>Cancel</Button></div>
      </form>
    </Panel>
  ) : sel ? (
    <Panel title={sel.receiptNo}>
      {node}
      <Kv rows={[["Supplier", sel.supplier], ["Expected", sel.eta], ["Status", label(sel.backendStatus)]]} />
      {STEP[sel.backendStatus] >= 0 && <Steps names={PATH} current={STEP[sel.backendStatus]} />}
      {sel.backendStatus === "AWAITING_GRN" && (
        <div className="kv" style={{ gap: 12 }}>
          <b>Goods received</b>
          {lines.map((l) => (
            <div key={l.id} style={{ display: "block" }}>
              <div style={{ fontSize: 13, marginBottom: 4 }}>{l.item?.name} <span className="muted">expected {l.expectedQuantity}</span></div>
              <div className="row"><Input aria-label={`Received ${l.item?.name}`} type="number" min="0" value={got[l.id] ?? l.expectedQuantity} onChange={(e) => setGot({ ...got, [l.id]: e.target.value })} />
                <Select aria-label="Condition" value={got[`c${l.id}`] || "GOOD"} onChange={(e) => setGot({ ...got, [`c${l.id}`]: e.target.value })} options={["GOOD", "DAMAGED", "SHORT"].map((c) => ({ value: c, label: label(c) }))} /></div>
            </div>
          ))}
          <Button variant="primary" busy={busy} onClick={confirm}>Confirm GRN</Button>
        </div>
      )}
      {NEXT[sel.backendStatus] && sel.backendStatus !== "AWAITING_GRN" && <Button variant="primary" busy={busy} onClick={advance}>Mark as {label(NEXT[sel.backendStatus]).toLowerCase()}</Button>}
      {DONE.includes(sel.backendStatus) && <Button icon={Download} onClick={() => run(() => downloadFile(`/api/expected-receipts/${sel.id}/grn`, `GRN-${sel.receiptNo}.pdf`), "GRN downloaded.")}>Download GRN (PDF)</Button>}
    </Panel>
  ) : <Panel title="Details"><p className="muted">Select a receipt to move it forward or confirm the goods.</p></Panel>;

  return (
    <Split panel={panel}>
      <PageHeader title="Receiving" sub="Expected supplier receipts and goods-received confirmation"
        actions={<><LinkButton to="/reports?type=grns" icon={FileText}>GRN report</LinkButton><Button variant="primary" icon={Plus} onClick={() => { clear(); setMode("new"); }}>New expected receipt</Button></>} />
      <Tabs value={tab} onChange={(t) => { setTab(t); setSelId(null); }} tabs={[{ value: "open", label: "Expected receipts" }, { value: "done", label: "Confirmed GRNs" }]} />
      <DataTable columns={cols} rows={rows} selectedKey={selId} onRowClick={(r) => { setSelId(r.id); setMode("view"); clear(); }} empty="No receipts here." />
    </Split>
  );
}
