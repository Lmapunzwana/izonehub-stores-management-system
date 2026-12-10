import { useState, useEffect } from "react";
import { NavLink, Link, useNavigate, useLocation } from "react-router-dom";
import { LayoutDashboard, Package, PackageCheck, ClipboardList, Undo2, ClipboardCheck, FolderKanban, Store, Users, ScrollText, CreditCard, ShieldCheck, ChevronsLeft, ArrowLeft, LogOut } from "lucide-react";
import { useAppData } from "../context/AppDataContext";
import { apiFetch } from "../api";

export const Logo = ({ size = 28 }) => (
  <svg width={size} height={size * 0.86} viewBox="0 0 28 24" aria-hidden="true">
    <g transform="translate(6 0) skewX(-22)"><rect width="9" height="10" rx="2" fill="#2a3bb5" /><rect x="12" width="9" height="10" rx="2" fill="#25b235" /><rect y="13" width="9" height="10" rx="2" fill="#25b235" /><rect x="12" y="13" width="9" height="10" rx="2" fill="#2a3bb5" /></g>
  </svg>
);

const ADMIN = "SYSTEM_ADMINISTRATOR", CENTRAL = "CENTRAL_STORE_MANAGER", SITE = "SITE_STORE_MANAGER";
const MANAGE = [ADMIN, CENTRAL, SITE], HQ = [ADMIN, CENTRAL];

export const APP_NAV = [
  { label: "Overview", items: [{ to: "/", text: "Dashboard", icon: LayoutDashboard, end: true }] },
  { label: "Stock", items: [
    { to: "/inventory", text: "Inventory", icon: Package, roles: MANAGE, badge: "items" },
    { to: "/receiving", text: "Receiving", icon: PackageCheck, roles: HQ, badge: "expectedReceipts" },
    { to: "/requests", text: "Requests & dispatch", icon: ClipboardList, roles: MANAGE, badge: "materialRequests" },
    { to: "/returns", text: "Returns & discrepancies", icon: Undo2, roles: MANAGE, badge: "discrepancies" },
    { to: "/stock-counts", text: "Stock counts", icon: ClipboardCheck, roles: MANAGE, badge: "stockCounts" },
  ] },
  { label: "Manage", items: [
    { to: "/projects", text: "Projects", icon: FolderKanban, roles: MANAGE },
    { to: "/stores", text: "Stores & suppliers", icon: Store, roles: HQ },
  ] },
];
export const ADMIN_NAV = [
  { label: "Access", items: [{ to: "/admin/people", text: "People & access", icon: Users, roles: HQ }] },
  { label: "System", items: [
    { to: "/admin/audit", text: "Audit trail", icon: ScrollText, roles: HQ },
    { to: "/admin/system", text: "Billing & system", icon: CreditCard, roles: [ADMIN] },
  ] },
];

export default function Layout({ children }) {
  const { user, badges } = useAppData();
  const nav = useNavigate();
  const { pathname } = useLocation();
  const [collapsed, setCollapsed] = useState(() => localStorage.getItem("nsv.sidebar") === "1");
  useEffect(() => { localStorage.setItem("nsv.sidebar", collapsed ? "1" : "0"); }, [collapsed]);
  const admin = pathname.startsWith("/admin");
  const roles = user?.roles || [];
  const can = (r) => !r || r.some((x) => roles.includes(x));
  const groups = (admin ? ADMIN_NAV : APP_NAV).map((g) => ({ ...g, items: g.items.filter((i) => can(i.roles)) })).filter((g) => g.items.length);

  async function logout() {
    try { await apiFetch("/api/auth/logout", { method: "POST" }); } catch { /* the cookies are cleared either way */ }
    window.location.href = "/login";
  }

  const link = (i) => {
    const n = i.badge ? badges?.[i.badge] : 0;
    return (
      <NavLink key={i.to} to={i.to} end={i.end} className={({ isActive }) => `nav-link ${isActive ? "active" : ""}`} aria-label={i.text} title={collapsed ? i.text : undefined}>
        <i.icon size={18} aria-hidden="true" /><span className="nav-text">{i.text}</span>
        {n > 0 && i.badge !== "items" && <span className="nav-count">{n}</span>}
      </NavLink>
    );
  };

  return (
    <div className="app">
      <aside className={`sidebar ${collapsed ? "collapsed" : ""}`}>
        <div className="brand"><Logo /><span className="brand-text">{admin ? "NSV Admin" : "NSV Stores"}</span></div>
        <nav aria-label="Main">
          {admin && <div className="nav-group"><Link to="/" className="nav-link"><ArrowLeft size={18} aria-hidden="true" /><span className="nav-text">Back to app</span></Link></div>}
          {groups.map((g) => (
            <div className="nav-group" key={g.label}>
              <div className="nav-label">{g.label}</div>
              {g.items.map(link)}
            </div>
          ))}
        </nav>
        <div className="side-foot">
          {!admin && can(HQ) && <Link to="/admin/people" className="nav-link"><ShieldCheck size={18} aria-hidden="true" /><span className="nav-text">Administration</span></Link>}
          <button className="nav-btn" onClick={logout}><LogOut size={18} aria-hidden="true" /><span className="nav-text">Sign out</span></button>
          <button className="nav-btn" onClick={() => setCollapsed(!collapsed)} aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"} aria-expanded={!collapsed}>
            <ChevronsLeft size={18} aria-hidden="true" style={{ transform: collapsed ? "rotate(180deg)" : "none" }} /><span className="nav-text">Collapse</span>
          </button>
        </div>
      </aside>
      <div className="main">
        <div className="topbar"><span>{user?.fullName}</span><span aria-hidden="true">·</span><span>{(user?.roles || []).map((r) => r.replace(/_/g, " ").toLowerCase()).join(", ")}</span></div>
        <div className="content">{children}</div>
      </div>
    </div>
  );
}
