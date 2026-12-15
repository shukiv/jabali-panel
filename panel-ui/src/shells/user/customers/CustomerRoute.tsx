import { Spin } from "antd";
import { Navigate } from "react-router";
import { useAuth } from "../../../auth/AuthContext";
import { CustomersPage } from "./CustomersPage";

export function CustomerRoute() {
  const { canManageCustomers, isLoading } = useAuth();
  if (isLoading) return <Spin />;
  return canManageCustomers ? (
    <CustomersPage />
  ) : (
    <Navigate to="/jabali-panel/dashboard" replace />
  );
}
