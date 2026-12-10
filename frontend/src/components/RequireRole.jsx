import { useAppData } from "../context/AppDataContext";
import { ErrorPage } from "../pages/ErrorPage";

// UI convenience only. The API checks permissions on every request; this just avoids showing a page it will refuse.
export default function RequireRole({ role, children }) {
  const { user } = useAppData();
  const required = Array.isArray(role) ? role : [role];
  return required.some((r) => (user?.roles || []).includes(r)) ? children : <ErrorPage code={403} />;
}
