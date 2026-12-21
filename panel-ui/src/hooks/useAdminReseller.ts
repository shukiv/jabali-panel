import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiClient } from "../apiClient";
import type { ResellerPackage } from "./useResellerPackages";

export type AdminReseller = {
  is_reseller: boolean;
  parent: { id: string; username: string | null } | null;
  quota: { max_accounts: number; max_disk_mb: number; max_bandwidth_mb: number };
  allocated: { accounts: number; disk_mb: number; bandwidth_mb: number };
  allowed_packages: { id: string; name: string; disk_quota_mb: number; bandwidth_quota_mb: number }[];
  own_packages: ResellerPackage[];
  customers: { id: string; username: string | null; package_id: string | null; package_name: string | null; suspended: boolean; suspended_with_reseller: boolean }[];
};

export function useAdminReseller(userID: string) {
  return useQuery({
    queryKey: ["admin-user-reseller", userID],
    queryFn: async () => (await apiClient.get<AdminReseller>(`/admin/users/${userID}/reseller`)).data,
    enabled: userID !== "",
  });
}

export function useAdminResellerMutations(userID: string, targetID = userID) {
  const qc = useQueryClient();
  const invalidate = () => {
      qc.invalidateQueries({ queryKey: ["admin-user-reseller", userID] });
      if (targetID !== userID) qc.invalidateQueries({ queryKey: ["admin-user-reseller", targetID] });
      qc.invalidateQueries({ queryKey: ["list", "users"] });
  };
  const make = useMutation({ mutationFn: async () => (await apiClient.post(`/admin/users/${targetID}/reseller`)).data, onSuccess: invalidate });
  const unmake = useMutation({ mutationFn: async () => (await apiClient.delete(`/admin/users/${targetID}/reseller`)).data, onSuccess: invalidate });
  const quota = useMutation({ mutationFn: async (body: AdminReseller["quota"]) => (await apiClient.put(`/admin/users/${targetID}/reseller/quota`, body)).data, onSuccess: invalidate });
  const packages = useMutation({ mutationFn: async (package_ids: string[]) => (await apiClient.put(`/admin/users/${targetID}/reseller/packages`, { package_ids })).data, onSuccess: invalidate });
  const attach = useMutation({ mutationFn: async (user_id: string) => (await apiClient.post(`/admin/users/${targetID}/reseller/customers`, { user_id })).data, onSuccess: invalidate });
  const detach = useMutation({ mutationFn: async (customerID: string) => (await apiClient.delete(`/admin/users/${targetID}/reseller/customers/${customerID}`)).data, onSuccess: invalidate });
  return { make, unmake, quota, packages, attach, detach };
}
