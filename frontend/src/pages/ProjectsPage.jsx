import { useMemo, useState } from "react";
import { Plus, FileText, X } from "lucide-react";
import { apiFetch } from "../api";
import { useAppData } from "../context/AppDataContext";
import { PageHeader, Button, LinkButton, Tabs, Input, Select, Field, Badge, DataTable, Split, Panel, Kv, useAction, tone } from "../components/ui";

export default function ProjectsPage() {
  const { projects, stores, users, refreshAll } = useAppData();
  const [tab, setTab] = useState("projects");
  const [q, setQ] = useState("");
  const [selId, setSelId] = useState(null);
  const [mode, setMode] = useState("view");
  const [form, setForm] = useState({ code: "", name: "", siteStoreId: "", budget: "" });
  const [emp, setEmp] = useState("");
  const { node, run, busy, clear } = useAction();

  const rows = useMemo(() => projects.filter((p) => `${p.code} ${p.name} ${p.manager}`.toLowerCase().includes(q.toLowerCase())), [projects, q]);
  const team = useMemo(() => projects.flatMap((p) => (p.original.assignedEmployees || []).map((e) => ({ id: `${p.id}-${e.id}`, employee: e.fullName, email: e.email, project: `${p.code} · ${p.name}` }))), [projects]);
  const sel = projects.find((p) => p.id === selId);
  const assigned = sel?.original?.assignedEmployees || [];
  const set = (k) => (e) => setForm({ ...form, [k]: e.target.value });
  const call = (method, path, msg) => run(async () => { await apiFetch(path, { method }); await refreshAll(); }, msg);

  const create = (e) => { e.preventDefault(); return run(async () => {
    const p = await apiFetch("/api/projects", { method: "POST", body: { code: form.code.trim(), name: form.name.trim(), siteStoreId: form.siteStoreId, budgetCeiling: form.budget ? Number(form.budget) : undefined } });
    await refreshAll(); setMode("view"); setSelId(p.id); setForm({ code: "", name: "", siteStoreId: "", budget: "" });
  }, "Project created."); };

  const cols = [{ key: "code", label: "Code" }, { key: "name", label: "Project" }, { key: "site", label: "Site store", render: (p) => p.original.siteStore?.name || "—" }, { key: "manager", label: "Manager" },
    { key: "budget", label: "Budget", right: true, render: (p) => Number(p.budget).toLocaleString() }, { key: "status", label: "Status", render: (p) => <Badge tone={p.status === "Active" ? "ok" : "info"}>{p.status}</Badge> }];

  const panel = mode === "new" ? (
    <Panel title="New project">
      <form className="kv" style={{ gap: 14 }} onSubmit={create}>{node}
        <Field label="Code" htmlFor="c"><Input id="c" required value={form.code} onChange={set("code")} /></Field>
        <Field label="Project name" htmlFor="n"><Input id="n" required value={form.name} onChange={set("name")} /></Field>
        <Field label="Site store" htmlFor="s"><Select id="s" required value={form.siteStoreId} onChange={set("siteStoreId")} placeholder="Choose…" options={stores.filter((s) => s.active !== false && s.type !== "CENTRAL").map((s) => ({ value: s.id, label: s.name }))} /></Field>
        <Field label="Budget ceiling" htmlFor="b"><Input id="b" type="number" min="0" value={form.budget} onChange={set("budget")} /></Field>
        <div className="row"><Button variant="primary" type="submit" busy={busy}>Create project</Button><Button type="button" onClick={() => setMode("view")}>Cancel</Button></div>
      </form>
    </Panel>
  ) : sel ? (
    <Panel title={sel.name}>{node}
      <Kv rows={[["Code", sel.code], ["Site store", sel.original.siteStore?.name], ["Manager", sel.manager], ["Budget ceiling", Number(sel.budget).toLocaleString()], ["Status", sel.status]]} />
      <b>Team</b>
      <div className="kv">{assigned.length === 0 && <span className="muted">No one assigned yet.</span>}
        {assigned.map((e) => <div key={e.id}><span>{e.fullName}</span><Button size="sm" aria-label={`Remove ${e.fullName}`} icon={X} busy={busy} onClick={() => call("DELETE", `/api/projects/${sel.id}/employees/${e.id}`, "Removed from the project.")} /></div>)}</div>
      {users.length > 0 && <div className="row"><Select aria-label="Employee to add" value={emp} onChange={(e) => setEmp(e.target.value)} placeholder="Add employee…" options={users.filter((u) => u.active && !assigned.some((a) => a.id === u.id)).map((u) => ({ value: u.id, label: u.fullName }))} />
        <Button disabled={!emp} busy={busy} onClick={async () => { await call("POST", `/api/projects/${sel.id}/employees/${emp}`, "Added to the project."); setEmp(""); }}>Add</Button></div>}
      {sel.status === "Active" ? <Button variant="danger" busy={busy} onClick={() => window.confirm(`Close ${sel.name}?`) && call("PUT", `/api/projects/${sel.id}/close`, "Project closed.")}>Close project</Button> : <Button busy={busy} onClick={() => call("PUT", `/api/projects/${sel.id}/reopen`, "Project reopened.")}>Reopen project</Button>}
    </Panel>
  ) : <Panel title="Details"><p className="muted">Select a project to manage its team and status.</p></Panel>;

  return (
    <Split panel={panel}>
      <PageHeader title="Projects" sub="Projects, their teams and stock consumption"
        actions={<><LinkButton to="/reports?type=project-consumption" icon={FileText}>Consumption report</LinkButton><Button variant="primary" icon={Plus} onClick={() => { clear(); setMode("new"); }}>New project</Button></>} />
      <Tabs value={tab} onChange={setTab} tabs={[{ value: "projects", label: "Projects" }, { value: "team", label: "Team" }]} />
      {tab === "projects" ? <>
        <div style={{ width: 280 }}><Input aria-label="Search projects" placeholder="Search code, name or manager" value={q} onChange={(e) => setQ(e.target.value)} /></div>
        <DataTable columns={cols} rows={rows} selectedKey={selId} onRowClick={(p) => { setSelId(p.id); setMode("view"); clear(); }} empty="No projects." />
      </> : <DataTable columns={[{ key: "employee", label: "Employee" }, { key: "email", label: "Email" }, { key: "project", label: "Project" }]} rows={team} empty="No one is assigned to a project." />}
    </Split>
  );
}
