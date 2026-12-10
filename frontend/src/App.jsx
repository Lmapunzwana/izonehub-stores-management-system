import { Routes, Route } from "react-router-dom";
import Layout from "./components/Layout";
import RequireAuth from "./components/RequireAuth";
import RequireRole from "./components/RequireRole";
import LoginPage from "./pages/LoginPage";
import Dashboard from "./pages/Dashboard";
import InventoryPage from "./pages/InventoryPage";
import ReceivingPage from "./pages/ReceivingPage";
import RequestsPage from "./pages/RequestsPage";
import ReturnsPage from "./pages/ReturnsPage";
import StockCountsPage from "./pages/StockCountsPage";
import ProjectsPage from "./pages/ProjectsPage";
import StoresPage from "./pages/StoresPage";
import ReportsPage from "./pages/ReportsPage";
import PeoplePage from "./pages/PeoplePage";
import AuditPage from "./pages/AuditPage";
import SystemPage from "./pages/SystemPage";
import { ErrorPage } from "./pages/ErrorPage";

const ADMIN = "SYSTEM_ADMINISTRATOR", CENTRAL = "CENTRAL_STORE_MANAGER", SITE = "SITE_STORE_MANAGER";
const MANAGE = [ADMIN, CENTRAL, SITE], HQ = [ADMIN, CENTRAL];
const guard = (roles, el) => <RequireRole role={roles}>{el}</RequireRole>;

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<LoginPage />} />
      <Route path="*" element={
        <RequireAuth>
          <Layout>
            <Routes>
              <Route path="/" element={<Dashboard />} />
              <Route path="/inventory" element={guard(MANAGE, <InventoryPage />)} />
              <Route path="/receiving" element={guard(HQ, <ReceivingPage />)} />
              <Route path="/requests" element={guard(MANAGE, <RequestsPage />)} />
              <Route path="/returns" element={guard(MANAGE, <ReturnsPage />)} />
              <Route path="/stock-counts" element={guard(MANAGE, <StockCountsPage />)} />
              <Route path="/projects" element={guard(MANAGE, <ProjectsPage />)} />
              <Route path="/stores" element={guard(HQ, <StoresPage />)} />
              <Route path="/reports" element={guard(HQ, <ReportsPage />)} />
              <Route path="/admin/people" element={guard(HQ, <PeoplePage />)} />
              <Route path="/admin/audit" element={guard(HQ, <AuditPage />)} />
              <Route path="/admin/system" element={guard([ADMIN], <SystemPage />)} />
              <Route path="/401" element={<ErrorPage code={401} />} />
              <Route path="/403" element={<ErrorPage code={403} />} />
              <Route path="/500" element={<ErrorPage code={500} />} />
              <Route path="*" element={<ErrorPage code={404} />} />
            </Routes>
          </Layout>
        </RequireAuth>
      } />
    </Routes>
  );
}
