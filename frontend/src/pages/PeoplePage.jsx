import { useMemo, useState } from "react";
import { Mail, X, Plus } from "lucide-react";
import { apiFetch } from "../api";
import { useAppData } from "../context/AppDataContext";
import { PageHeader, Button, Input, Select, Field, Badge, DataTable, Split, Panel, Kv, useAction } from "../components/ui";

const ROLES = ["SYSTEM_ADMINISTRATOR", "CENTRAL_STORE_MANAGER", "SITE_STORE_MANAGER", "STORES_OFFICER", "PROCUREMENT_OFFICER", "VIEWER"];
const SITE_ROLES = ["SITE_STORE_MANAGER", "STORES_OFFICER"];
const nice = (r) => r.replace(/_/g, " ").toLowerCase().replace(/^./, (c) => c.toUpperCase());
const toGrant = (g) => ({ role: g.r || g.role, siteId: g.s || g.siteId || "" });
const body = (gs) => gs.map((g) => ({ role: g.role, siteId: SITE_ROLES.includes(g.role) ? g.siteId : "" }));

export default function PeoplePage() {
  const { users, stores, addUser, refreshAll, user: me } = useAppData();
  const [q, setQ] = useState("");
  const [selId, setSelId] = useState(null);
  const [mode, setMode] = useState("view");
  const [inv, setInv] = useState({ fullName: "", email: "", role: "SITE_STORE_MANAGER", siteId: "" });
  const [grants, setGrants] = useState([]);
  const [add, setAdd] = useState({ role: "SITE_STORE_MANAGER", siteId: "" });
  const { node, run, busy, clear } = useAction();
  const sites = stores.filter((s) => s.active !== false).map((s) => ({ value: s.id, label: s.name }));
  const siteName = (id) => stores.find((s) => s.id === id)?.name || "";
  const rows = useMemo(() => users.filter((u) => `${u.fullName} ${u.email}`.toLowerCase().includes(q.toLowerCase())), [users, q]);
  const sel = users.find((u) => u.id === selId);
  const pick = (u) => { clear(); setSelId(u.id); setMode("view"); setGrants((u.grants || []).map(toGrant)); };

  const invite = (e) => { e.preventDefault(); return run(async () => {
    const u = await addUser({ fullName: inv.fullName.trim(), email: inv.email.trim(), grants: body([{ role: inv.role, siteId: inv.siteId }]) });
    setMode("view"); setSelId(u?.id); setInv({ fullName: "", email: "", role: "SITE_STORE_MANAGER", siteId: "" });
  }, "Invitation sent. They sign in with a code emailed to them."); };
  const act = (path, msg, method = "POST") => run(async () => { await apiFetch(`/api/users/${sel.id}/${path}`, { method, body: path === "grants" ? { grants: body(grants) } : undefined }); await refreshAll(); }, msg);

  const status = (u) => (!u.active ? <Badge tone="crit">Inactive</Badge> : u.lastLogin ? <Badge tone="ok">Active</Badge> : <Badge tone="warn">Invited</Badge>);
  const cols = [
    { key: "fullName", label: "Name" }, { key: "email", label: "Email" },
    { key: "roles", label: "Roles and sites", render: (u) => <span className="chips">{(u.grants || []).map((g, i) => <Badge key={i} tone="info">{nice(g.r)}{g.s ? ` · ${siteName(g.s)}` : ""}</Badge>)}</span> },
    { key: "lastLogin", label: "Last sign-in", render: (u) => (u.lastLogin ? new Date(u.lastLogin).toLocaleDateString() : "Never") }, { key: "st", label: "Status", render: status },
  ];
  const roleOpts = ROLES.map((r) => ({ value: r, label: nice(r) }));

  const panel = mode === "invite" ? (
    <Panel title="Invite user">
      <form className="kv" style={{ gap: 14 }} onSubmit={invite}>{node}
        <Field label="Full name" htmlFor="n"><Input id="n" required value={inv.fullName} onChange={(e) => setInv({ ...inv, fullName: e.target.value })} /></Field>
        <Field label="Email" htmlFor="e"><div className="input-icon"><Mail size={18} aria-hidden="true" /><input id="e" className="input" type="email" required placeholder="name@company.com" value={inv.email} onChange={(e) => setInv({ ...inv, email: e.target.value })} /></div></Field>
        <Field label="Role" htmlFor="r"><Select id="r" value={inv.role} onChange={(e) => setInv({ ...inv, role: e.target.value })} options={roleOpts} /></Field>
        {SITE_ROLES.includes(inv.role) && <Field label="Site" htmlFor="s"><Select id="s" required value={inv.siteId} onChange={(e) => setInv({ ...inv, siteId: e.target.value })} placeholder="Choose…" options={sites} /></Field>}
        <p className="hint">An invitation email is sent. No password is ever created.</p>
        <div className="row"><Button variant="primary" icon={Mail} type="submit" busy={busy}>Send invitation</Button><Button type="button" onClick={() => setMode("view")}>Cancel</Button></div>
      </form>
    </Panel>
  ) : sel ? (
    <Panel title={sel.fullName}>{node}
      <Kv rows={[["Email", sel.email], ["Last sign-in", sel.lastLogin ? new Date(sel.lastLogin).toLocaleString() : "Never"], ["Status", !sel.active ? "Inactive" : sel.lastLogin ? "Active" : "Invited"]]} />
      <b>Roles and sites</b>
      <div className="kv">{grants.map((g, i) => <div key={i}><span>{nice(g.role)}{g.siteId ? ` · ${siteName(g.siteId)}` : ""}</span><Button size="sm" aria-label="Remove role" icon={X} onClick={() => setGrants(grants.filter((_, j) => j !== i))} /></div>)}</div>
      <div className="row"><Select aria-label="Role to add" value={add.role} onChange={(e) => setAdd({ ...add, role: e.target.value })} options={roleOpts} />
        {SITE_ROLES.includes(add.role) && <Select aria-label="Site" value={add.siteId} onChange={(e) => setAdd({ ...add, siteId: e.target.value })} placeholder="Site…" options={sites} />}
        <Button size="sm" aria-label="Add role" icon={Plus} disabled={SITE_ROLES.includes(add.role) && !add.siteId} onClick={() => setGrants([...grants, { role: add.role, siteId: SITE_ROLES.includes(add.role) ? add.siteId : "" }])} /></div>
      <Button variant="primary" busy={busy} onClick={() => act("grants", "Roles saved. They apply at their next sign-in.", "PUT")}>Save roles</Button>
      <div className="row" style={{ flexWrap: "wrap" }}>
        {sel.active ? <Button variant="danger" busy={busy} disabled={sel.id === me?.id} onClick={() => window.confirm(`Deactivate ${sel.fullName}?`) && act("deactivate", "Deactivated.")}>Deactivate</Button> : <Button busy={busy} onClick={() => act("activate", "Reactivated.")}>Reactivate</Button>}
        <Button busy={busy} onClick={() => act("sessions/revoke", "All their sessions were signed out.")}>Sign out everywhere</Button>
      </div>
    </Panel>
  ) : <Panel title="Details"><p className="muted">Select a person to change their roles, or invite someone new.</p></Panel>;

  return (
    <Split panel={panel}>
      <PageHeader title="People & access" sub="Invite people and control what they can do. Sign-in is by emailed code, never a password."
        actions={<Button variant="primary" icon={Mail} onClick={() => { clear(); setMode("invite"); }}>Invite user</Button>} />
      <div style={{ width: 280 }}><Input aria-label="Search people" placeholder="Search name or email" value={q} onChange={(e) => setQ(e.target.value)} /></div>
      <DataTable columns={cols} rows={rows} selectedKey={selId} onRowClick={pick} empty="No users." />
    </Split>
  );
}
