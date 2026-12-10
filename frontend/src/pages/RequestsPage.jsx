import { useMemo, useState } from "react";
import { Plus, FileText, Download, Trash2 } from "lucide-react";
import { apiFetch, downloadFile } from "../api";
import { useAppData } from "../context/AppDataContext";
import { PageHeader, Button, LinkButton, Tabs, Input, Select, Field, Badge, DataTable, Split, Panel, Kv, Steps, useAction, tone } from "../components/ui";

const FLOW = ["Draft", "Pending approval", "Approved", "In transit", "Received"];
const STEP = { Draft: 0, "Pending Approval": 1, "Pending Central Approval": 1, Approved: 2, "In Transit": 3, Received: 4, "Received (Discrepancy)": 4 };
const ISSUES = ["Pending Approval", "Pending Central Approval", "Approved", "In Transit", "Received (Discrepancy)"];
const BLANK = { projectId: "", requestingStoreId: "", sourceStoreId: "", notes: "", lines: [{ itemId: "", qty: "" }] };

export default function RequestsPage() {
  const { materialRequests, projects, stores, items, defaultStoreId, refreshAll } = useAppData();
  const [tab, setTab] = useState("mine");
  const [q, setQ] = useState("");
  const [selId, setSelId] = useState(null);
  const [mode, setMode] = useState("view");
  const [form, setForm] = useState(BLANK);
  const [qty, setQty] = useState({});
  const [collector, setCollector] = useState({ name: "", id: "" });
  const [reason, setReason] = useState("");
  const { node, run, busy, clear } = useAction();

  const rows = useMemo(() => materialRequests.filter((r) => (tab === "mine" || ISSUES.includes(r.status)) && `${r.requestNo} ${r.project} ${r.sourceStore} ${r.requestingStore}`.toLowerCase().includes(q.toLowerCase())), [materialRequests, tab, q]);
  const sel = materialRequests.find((r) => r.id === selId);
  const raw = sel?.original?.lines || [];
  const post = (path, body, msg) => run(async () => { await apiFetch(`/api/material-requests/${sel.id}/${path}`, { method: "POST", body }); await refreshAll(); setQty({}); setReason(""); }, msg);
  const lineQty = (key) => raw.map((l) => ({ lineId: l.id, quantity: Number(qty[l.id] ?? l[key] ?? l.requestedQuantity) }));
  const setF = (k) => (e) => setForm({ ...form, [k]: e.target.value });
  const setLine = (i, k, v) => setForm({ ...form, lines: form.lines.map((l, j) => (j === i ? { ...l, [k]: v } : l)) });
  const storeOpts = stores.filter((s) => s.active !== false).map((s) => ({ value: s.id, label: s.name }));

  const create = (submit) => run(async () => {
    const created = await apiFetch("/api/material-requests", { method: "POST", body: {
      requestingStoreId: form.requestingStoreId || defaultStoreId, sourceStoreId: form.sourceStoreId, projectId: form.projectId, transferReason: form.notes || "Requested via the app",
      lines: form.lines.filter((l) => l.itemId).map((l) => ({ itemId: l.itemId, requestedQuantity: Number(l.qty) })) } });
    if (submit) await apiFetch(`/api/material-requests/${created.id}/submit`, { method: "POST" });
    await refreshAll(); setMode("view"); setForm(BLANK); setSelId(created.id);
  }, submit ? "Request submitted for approval." : "Draft saved.");

  const cols = [
    { key: "requestNo", label: "Request" }, { key: "project", label: "Project" }, { key: "requestingStore", label: "For store" }, { key: "sourceStore", label: "From store" },
    { key: "n", label: "Items", right: true, render: (r) => r.lines.length }, { key: "status", label: "Status", render: (r) => <Badge tone={tone(r.status)}>{r.status}</Badge> },
  ];

  const qtyInputs = (key) => raw.map((l) => (
    <div key={l.id} className="row" style={{ justifyContent: "space-between" }}>
      <span style={{ fontSize: 13 }}>{l.item?.name}<br /><span className="muted">{key === "approvedQuantity" ? `requested ${l.requestedQuantity}` : `dispatched ${l.dispatchedQuantity ?? "—"}`}</span></span>
      <div style={{ width: 100 }}><Input aria-label={`Quantity ${l.item?.name}`} type="number" min="0" value={qty[l.id] ?? (key === "approvedQuantity" ? l.requestedQuantity : l.dispatchedQuantity ?? l.approvedQuantity)} onChange={(e) => setQty({ ...qty, [l.id]: e.target.value })} /></div>
    </div>
  ));
  const rejectBox = (
    <>
      <Field label="Rejection reason" htmlFor="rj"><Input id="rj" value={reason} onChange={(e) => setReason(e.target.value)} /></Field>
      <Button variant="danger" busy={busy} disabled={!reason.trim()} onClick={() => post("reject", { reason }, "Request rejected.")}>Reject</Button>
    </>
  );

  const panel = mode === "new" ? (
    <Panel title="New request">
      <form className="kv" style={{ gap: 14 }} onSubmit={(e) => { e.preventDefault(); create(true); }}>{node}
        <Field label="Project" htmlFor="p"><Select id="p" required value={form.projectId} onChange={setF("projectId")} placeholder="Choose…" options={projects.filter((p) => p.status === "Active").map((p) => ({ value: p.id, label: `${p.code} · ${p.name}` }))} /></Field>
        <Field label="Requesting store" htmlFor="rs"><Select id="rs" value={form.requestingStoreId || defaultStoreId || ""} onChange={setF("requestingStoreId")} options={storeOpts} /></Field>
        <Field label="Source store" htmlFor="ss"><Select id="ss" required value={form.sourceStoreId} onChange={setF("sourceStoreId")} placeholder="Choose…" options={storeOpts} /></Field>
        {form.lines.map((l, i) => (
          <div key={i} className="row">
            <Select aria-label="Item" value={l.itemId} onChange={(e) => setLine(i, "itemId", e.target.value)} placeholder="Item…" options={items.map((it) => ({ value: it.id, label: `${it.code} · ${it.name}` }))} />
            <div style={{ width: 90 }}><Input aria-label="Quantity" type="number" min="1" placeholder="Qty" value={l.qty} onChange={(e) => setLine(i, "qty", e.target.value)} /></div>
            {form.lines.length > 1 && <Button type="button" size="sm" aria-label="Remove line" icon={Trash2} onClick={() => setForm({ ...form, lines: form.lines.filter((_, j) => j !== i) })} />}
          </div>
        ))}
        <Button type="button" size="sm" icon={Plus} onClick={() => setForm({ ...form, lines: [...form.lines, { itemId: "", qty: "" }] })}>Add item</Button>
        <Field label="Reason" htmlFor="rn"><Input id="rn" value={form.notes} onChange={setF("notes")} /></Field>
        <div className="row"><Button variant="primary" type="submit" busy={busy}>Submit</Button><Button type="button" busy={busy} onClick={() => create(false)}>Save draft</Button><Button type="button" onClick={() => setMode("view")}>Cancel</Button></div>
      </form>
    </Panel>
  ) : sel ? (
    <Panel title={sel.requestNo}>
      {node}
      <Kv rows={[["Project", sel.project], ["Raised by", sel.requestedBy], ["For store", sel.requestingStore], ["From store", sel.sourceStore], ["Status", sel.status]]} />
      {sel.status !== "Rejected" && <Steps names={FLOW} current={STEP[sel.status] ?? 0} />}
      <div className="kv">{sel.lines.map((l, i) => <div key={i}><span>{l.item}</span><span>{l.requested}{l.approved != null ? ` → ${l.approved}` : ""}{l.received != null ? ` · got ${l.received}` : ""}</span></div>)}</div>
      {sel.status === "Draft" && <div className="row"><Button variant="primary" busy={busy} onClick={() => post("submit", undefined, "Submitted for approval.")}>Submit</Button><Button icon={Trash2} busy={busy} onClick={() => window.confirm("Delete this draft?") && run(async () => { await apiFetch(`/api/material-requests/${sel.id}`, { method: "DELETE" }); await refreshAll(); setSelId(null); }, "Draft deleted.")}>Delete</Button></div>}
      {sel.status === "Pending Approval" && <>{qtyInputs("approvedQuantity")}<Button variant="primary" busy={busy} onClick={() => post("approve", { lines: lineQty("requestedQuantity") }, "Approved.")}>Approve quantities</Button>{rejectBox}</>}
      {sel.status === "Pending Central Approval" && <><Button variant="primary" busy={busy} onClick={() => post("central-approve", undefined, "Approved by Central.")}>Central approve</Button>{rejectBox}</>}
      {sel.status === "Approved" && <>
        <Field label="Collector name" htmlFor="cn"><Input id="cn" value={collector.name} onChange={(e) => setCollector({ ...collector, name: e.target.value })} /></Field>
        <Field label="Collector employee ID" htmlFor="ci"><Input id="ci" value={collector.id} onChange={(e) => setCollector({ ...collector, id: e.target.value })} /></Field>
        <Button variant="primary" busy={busy} disabled={!collector.name.trim()} onClick={() => post("dispatch", { collectorName: collector.name.trim(), collectorEmployeeId: collector.id.trim() || "N/A" }, "Dispatched. Stock has left the source store.")}>Dispatch</Button></>}
      {sel.status === "In Transit" && <>{qtyInputs("dispatchedQuantity")}<Button variant="primary" busy={busy} onClick={() => post("receive", { lines: lineQty("dispatchedQuantity") }, "Receipt recorded. Any difference was logged as a discrepancy.")}>Confirm received</Button></>}
      {["In Transit", "Received", "Received (Discrepancy)"].includes(sel.status) && <Button icon={Download} onClick={() => run(() => downloadFile(`/api/material-requests/${sel.id}/dispatch-note`, `dispatch-note-${sel.requestNo}.pdf`), "Dispatch note downloaded.")}>Dispatch note (PDF)</Button>}
    </Panel>
  ) : <Panel title="Details"><p className="muted">Select a request to see its next step.</p></Panel>;

  return (
    <Split panel={panel}>
      <PageHeader title="Requests & dispatch" sub="Site requests, approval, dispatch to a collector, and receipt on site"
        actions={<><LinkButton to="/reports?type=project-consumption" icon={FileText}>Consumption report</LinkButton><Button variant="primary" icon={Plus} onClick={() => { clear(); setMode("new"); }}>New request</Button></>} />
      <Tabs value={tab} onChange={setTab} tabs={[{ value: "mine", label: "My requests" }, { value: "issues", label: "Issues & dispatch" }]} />
      <div style={{ width: 280 }}><Input aria-label="Search requests" placeholder="Search request, project or store" value={q} onChange={(e) => setQ(e.target.value)} /></div>
      <DataTable columns={cols} rows={rows} selectedKey={selId} onRowClick={(r) => { setSelId(r.id); setMode("view"); clear(); setQty({}); }} empty="No requests." />
    </Split>
  );
}
