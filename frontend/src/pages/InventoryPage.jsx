import { useEffect, useMemo, useState } from "react";
import { Plus, FileText } from "lucide-react";
import { apiFetch } from "../api";
import { fetchStockRows, useAppData } from "../context/AppDataContext";
import { PageHeader, Button, LinkButton, Tabs, Chips, Input, Select, Field, Badge, DataTable, Split, Panel, Kv, useAction, tone } from "../components/ui";

const UNITS = ["Piece", "Box", "Bag", "Metre", "Kilogram", "Litre"];
const EMPTY = { name: "", code: "", description: "", category: "", unit: "Piece", reorder: "0" };

export default function InventoryPage() {
  const { items, addItem, updateItem, deactivateItem, refreshAll, user } = useAppData();
  const [tab, setTab] = useState("items");
  const [q, setQ] = useState("");
  const [status, setStatus] = useState("all");
  const [selId, setSelId] = useState(null);
  const [mode, setMode] = useState("view"); // view | add | edit
  const [form, setForm] = useState(EMPTY);
  const [cats, setCats] = useState([]);
  const [byStore, setByStore] = useState(null);
  const { node, run, busy, clear } = useAction();
  const canEdit = (user?.roles || []).some((r) => ["SYSTEM_ADMINISTRATOR", "CENTRAL_STORE_MANAGER"].includes(r));

  useEffect(() => { apiFetch("/api/items/categories").then((c) => setCats(Array.isArray(c) ? c.map((x) => (typeof x === "string" ? x : x.name)) : [])).catch(() => {}); }, []);
  useEffect(() => { if (tab === "store" && !byStore) fetchStockRows().then((r) => setByStore(r.map((x, i) => ({ ...x, id: i })))).catch(() => setByStore([])); }, [tab, byStore]);

  const rows = useMemo(() => items.filter((i) => (status === "all" || (status === "low") === (i.status.label === "Low Stock")) && `${i.code} ${i.name} ${i.category}`.toLowerCase().includes(q.toLowerCase())), [items, q, status]);
  const sel = items.find((i) => i.id === selId);
  const set = (k) => (e) => setForm({ ...form, [k]: e.target.value });

  const open = (m, i) => { clear(); setMode(m); setForm(i ? { name: i.name, code: i.code, description: i.original.description || "", category: i.category || "", unit: i.original.unitOfMeasure || "Piece", reorder: String(i.reorderPoint) } : { ...EMPTY, category: cats[0] || "" }); };
  async function save(e) {
    e.preventDefault();
    const body = { name: form.name.trim(), code: form.code.trim().toUpperCase(), description: form.description.trim() || null, unitOfMeasure: form.unit, category: form.category.toUpperCase(), reorderThreshold: Number(form.reorder) || 0 };
    const r = await run(() => (mode === "edit" ? updateItem(sel.id, body) : addItem(body)), mode === "edit" ? "Item updated." : "Item added.");
    if (r.ok) setMode("view");
  }

  const cols = [
    { key: "code", label: "Code" }, { key: "name", label: "Item" }, { key: "category", label: "Category" },
    { key: "available", label: "Available", right: true }, { key: "reserved", label: "Reserved", right: true }, { key: "incoming", label: "In transit", right: true },
    { key: "reorderPoint", label: "Reorder at", right: true }, { key: "status", label: "Status", render: (i) => <Badge tone={i.status.label === "Low Stock" ? "crit" : "ok"}>{i.status.label}</Badge> },
  ];
  const storeCols = [{ key: "store", label: "Store" }, { key: "itemCode", label: "Code" }, { key: "onHand", label: "On hand", right: true }, { key: "reserved", label: "Reserved", right: true }, { key: "available", label: "Available", right: true }, { key: "inTransit", label: "Transit", right: true }, { key: "frozen", label: "Frozen", right: true }, { key: "damaged", label: "Damaged", right: true }];

  const panel = mode !== "view" ? (
    <Panel title={mode === "edit" ? "Edit item" : "Add item"}>
      <form className="kv" style={{ gap: 14 }} onSubmit={save}>
        {node}
        <Field label="Item name" htmlFor="n"><Input id="n" required value={form.name} onChange={set("name")} /></Field>
        <Field label="Code" htmlFor="c"><Input id="c" required value={form.code} onChange={set("code")} /></Field>
        <Field label="Category" htmlFor="cat"><Select id="cat" required value={form.category} onChange={set("category")} placeholder="Choose…" options={(cats.length ? cats : [form.category].filter(Boolean)).map((c) => ({ value: c, label: c }))} /></Field>
        <Field label="Unit of measure" htmlFor="u"><Select id="u" value={form.unit} onChange={set("unit")} options={UNITS.map((u) => ({ value: u, label: u }))} /></Field>
        <Field label="Reorder threshold" htmlFor="r" hint="Stock at or below this shows as Low Stock."><Input id="r" type="number" min="0" value={form.reorder} onChange={set("reorder")} /></Field>
        <Field label="Description" htmlFor="d"><Input id="d" value={form.description} onChange={set("description")} /></Field>
        <div className="row"><Button variant="primary" type="submit" busy={busy}>Save item</Button><Button type="button" onClick={() => setMode("view")}>Cancel</Button></div>
      </form>
    </Panel>
  ) : sel ? (
    <Panel title={sel.name}>
      {node}
      <Kv rows={[["Code", sel.code], ["Category", sel.category], ["Available", sel.available], ["Reserved", sel.reserved], ["In transit", sel.incoming], ["Frozen", sel.frozen], ["Reorder at", sel.reorderPoint]]} />
      <Badge tone={tone(sel.status.label)}>{sel.status.label}</Badge>
      {canEdit && <div className="row"><Button onClick={() => open("edit", sel)}>Edit</Button><Button variant="danger" busy={busy} onClick={() => window.confirm(`Archive ${sel.name}? Its history is kept.`) && run(async () => { await deactivateItem(sel.id); setSelId(null); }, "Item archived.")}>Archive</Button></div>}
    </Panel>
  ) : <Panel title="Details"><p className="muted">Select an item to see stock and actions.</p></Panel>;

  return (
    <Split panel={panel}>
      <PageHeader title="Inventory" sub="Items and stock by store in one place"
        actions={<><LinkButton to="/reports?type=current-stock" icon={FileText}>Stock report</LinkButton>{canEdit && <Button variant="primary" icon={Plus} onClick={() => open("add")}>Add item</Button>}</>} />
      <Tabs value={tab} onChange={setTab} tabs={[{ value: "items", label: "All items" }, { value: "store", label: "By store" }]} />
      {tab === "items" ? (
        <>
          <div className="toolbar"><div style={{ width: 280 }}><Input aria-label="Search items" placeholder="Search code, item or category" value={q} onChange={(e) => setQ(e.target.value)} /></div>
            <Chips value={status} onChange={setStatus} options={[{ value: "all", label: "All" }, { value: "low", label: "Low stock" }, { value: "ok", label: "In stock" }]} /></div>
          <DataTable columns={cols} rows={rows} selectedKey={selId} onRowClick={(i) => { setSelId(i.id); setMode("view"); clear(); }} empty="No items match." />
        </>
      ) : <DataTable columns={storeCols} rows={byStore || []} empty={byStore ? "No stock lines." : "Loading…"} pageSize={10} />}
    </Split>
  );
}
