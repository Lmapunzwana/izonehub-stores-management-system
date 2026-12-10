import { Navigate, useLocation } from "react-router-dom";
import { useAppData } from "../context/AppDataContext";

export default function RequireAuth({ children }) {
  const { user } = useAppData();
  const location = useLocation();
  return user ? children : <Navigate to="/login" state={{ from: location }} replace />;
}
