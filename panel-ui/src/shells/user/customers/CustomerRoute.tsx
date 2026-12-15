import { Navigate } from "react-router";
import { useAuth } from "../../../auth/AuthContext";
import { CustomersPage } from "./CustomersPage";

export function CustomerRoute() {
  const { canManageCustomers } = useAuth();
  return canManageCustomers
    ? <CustomersPage />
    : <Navigate to="/jabali-panel/dashboard" replace />;
}
