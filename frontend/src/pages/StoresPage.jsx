import { useMemo, useState } from "react";
import { Plus, FileText } from "lucide-react";
import { apiFetch } from "../api";
import { useAppData } from "../context/AppDataContext";
import { PageHeader, Button, LinkButton, Tabs, Input, Select, Field, Badge, DataTable, Split, Panel, Kv, useAction } from "../components/ui";

export default function StoresPage() {
  const { stores, suppliers, users, refreshAll } = useAppData();
  const [tab, setTab] = useState("stores");
  const [q, setQ] = useState("");
  const [selId, setSelId] = useState(null);
  const [mode, setMode] = useState("view"); // view | add | edit
  const [f, setF] = useState({});
  const { node, run, busy, clear } = useAction();
  const isStores = tab === "stores";
  const list = isStores ? stores : suppliers;
  const rows = useMemo(() => list.filter((x) => `${x.name} ${x.location || ""} ${x.email || ""}`.toLowerCase().includes(q.toLowerCase())), [list, q]);
  const sel = list.find((x) => x.id === selId);
  const set = (k) => (e) => setF({ ...f, [k]: e.target.value });
  const open = (m, x) => { clear(); setMode(m); setF(x ? (isStores ? { name: x.name, type: x.type, location: x.location || "", managerId: x.manager?.id || "" } : { name: x.name, email: x.email || "", phone: x.phone || "", address: x.address || "" }) : isStores ? { name: "", type: "SITE", location: "", managerId: "" } : { name: "", email: "", phone: "", address: "" }); };
  const path = isStores ? "/api/stores" : "/api/suppliers";
  const save = (e) => { e.preventDefault(); return run(async () => {
    const saved = await apiFetch(mode === "edit" ? `${path}/${sel.id}` : path, { method: mode === "edit" ? "PUT" : "POST", body: f });
    await refreshAll(); setMode("view"); if (saved?.id) setSelId(saved.id);
  }, isStores ? "Store saved." : "Supplier saved."); };
  const closeStore = () => run(async () => { const r = await apiFetch(`/api/stores/${sel.id}/close`, { method: "POST" }); await refreshAll(); return r; }, (r) => r?.closing ? "Closing: it becomes inactive once Central confirms the stock return." : "Store closed.");

  const sCols = [{ key: "name", label: "Store" }, { key: "type", label: "Type" }, { key: "location", label: "Location" }, { key: "m", label: "Manager", render: (s) => s.manager?.fullName || "Unassigned" }, { key: "a", label: "Status", render: (s) => <Badge tone={s.active === false ? "info" : "ok"}>{s.active === false ? "Closed" : "Active"}</Badge> }];
  const uCols = [{ key: "name", label: "Supplier" }, { key: "email", label: "Email" }, { key: "phone", label: "Phone" }, { key: "address", label: "Address" }];

  const form = (
    <form className="kv" style={{ gap: 14 }} onSubmit={save}>{node}
      <Field label="Name" htmlFor="n"><Input id="n" required value={f.name || ""} onChange={set("name")} /></Field>
      {isStores ? <>
        <Field label="Type" htmlFor="t"><Select id="t" value={f.type} onChange={set("type")} options={[{ value: "SITE", label: "Site store" }, { value: "CENTRAL", label: "Central store" }]} /></Field>
        <Field label="Location" htmlFor="l"><Input id="l" required value={f.location || ""} onChange={set("location")} /></Field>
        <Field label="Manager" htmlFor="m"><Select id="m" required value={f.managerId} onChange={set("managerId")} placeholder="Choose…" options={users.filter((u) => u.active).map((u) => ({ value: u.id, label: u.fullName }))} /></Field>
      </> : <>
        <Field label="Email" htmlFor="e"><Input id="e" type="email" value={f.email || ""} onChange={set("email")} /></Field>
        <Field label="Phone" htmlFor="p"><Input id="p" value={f.phone || ""} onChange={set("phone")} /></Field>
        <Field label="Address" htmlFor="a"><Input id="a" value={f.address || ""} onChange={set("address")} /></Field>
      </>}
      <div className="row"><Button variant="primary" type="submit" busy={busy}>Save</Button><Button type="button" onClick={() => setMode("view")}>Cancel</Button></div>
    </form>
  );
  const panel = mode !== "view" ? <Panel title={`${mode === "edit" ? "Edit" : "Add"} ${isStores ? "store" : "supplier"}`}>{form}</Panel>
    : sel ? <Panel title={sel.name}>{node}
        <Kv rows={isStores ? [["Type", sel.type], ["Location", sel.location], ["Manager", sel.manager?.fullName || "Unassigned"], ["Status", sel.active === false ? "Closed" : "Active"]] : [["Email", sel.email], ["Phone", sel.phone], ["Address", sel.address]]} />
        <div className="row"><Button onClick={() => open("edit", sel)}>Edit</Button>
          {isStores && (sel.active === false ? <Button busy={busy} onClick={() => run(async () => { await apiFetch(`/api/stores/${sel.id}/reopen`, { method: "PUT" }); await refreshAll(); }, "Store reopened.")}>Reopen</Button> : <Button variant="danger" busy={busy} onClick={() => window.confirm(`Close ${sel.name}?`) && closeStore()}>Close store</Button>)}
          {!isStores && <Button variant="danger" busy={busy} onClick={() => window.confirm(`Delete ${sel.name}?`) && run(async () => { await apiFetch(`/api/suppliers/${sel.id}`, { method: "DELETE" }); await refreshAll(); setSelId(null); }, "Supplier deleted.")}>Delete</Button>}</div>
      </Panel>
    : <Panel title="Details"><p className="muted">Select a row to see it, or add a new one.</p></Panel>;

  return (
    <Split panel={panel}>
      <PageHeader title="Stores & suppliers" sub="Master data used across stock, receiving and reports"
        actions={<><LinkButton to={isStores ? "/reports?type=current-stock" : "/reports?type=supplier-performance"} icon={FileText}>{isStores ? "Stock by store" : "Supplier performance"}</LinkButton><Button variant="primary" icon={Plus} onClick={() => open("add")}>{isStores ? "Add store" : "Add supplier"}</Button></>} />
      <Tabs value={tab} onChange={(t) => { setTab(t); setSelId(null); setMode("view"); setQ(""); clear(); }} tabs={[{ value: "stores", label: "Stores" }, { value: "suppliers", label: "Suppliers" }]} />
      <div style={{ width: 280 }}><Input aria-label="Search" placeholder="Search" value={q} onChange={(e) => setQ(e.target.value)} /></div>
      <DataTable columns={isStores ? sCols : uCols} rows={rows} selectedKey={selId} onRowClick={(x) => { setSelId(x.id); setMode("view"); clear(); }} empty={isStores ? "No stores." : "No suppliers."} />
    </Split>
  );
}
