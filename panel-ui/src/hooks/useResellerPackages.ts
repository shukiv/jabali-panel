import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { TFunction } from "i18next";

import { apiClient, getApiErrorMessage } from "../apiClient";
import {
  RESELLER_CUSTOMERS,
  RESELLER_OVERVIEW_KEY,
  type CustomerPackage,
} from "./useResellerCustomers";

export const RESELLER_PACKAGES = "reseller/packages";
export const RESELLER_PACKAGES_KEY = ["list", RESELLER_PACKAGES] as const;
export const MAX_RESELLER_PACKAGES = 20;

export type ResellerPackage = CustomerPackage & {
  base_package_id: string;
  base_package_name: string;
  customers: number;
  created_at: string;
  updated_at: string;
};

export const NUMERIC_FIELDS = [
  "disk_quota_mb",
  "bandwidth_quota_mb",
  "max_domains",
  "max_email_accounts",
  "max_databases",
  "max_database_users",
  "max_ftp_accounts",
  "max_background_workers",
] as const;
export const TOGGLE_FIELDS = [
  "ssh_enabled",
  "git_deploy_enabled",
  "composer_enabled",
] as const;
export const EDITABLE_FIELDS = [
  "name",
  ...NUMERIC_FIELDS,
  ...TOGGLE_FIELDS,
] as const;

export type PackageField = (typeof EDITABLE_FIELDS)[number];
export type PackageFields = Pick<ResellerPackage, PackageField>;
export type CreatePackageInput = PackageFields & { base_package_id: string };

// Codes the server pairs with a `field`, and codes that belong to the name.
const fieldCodes = new Set(["above_base", "not_finite", "unlimited_not_allowed"]);
const nameCodes = new Set(["name_taken", "invalid_name"]);
const messageCodes = new Set([
  "base_not_allowed",
  "package_limit",
  "package_in_use",
  "quota_disk",
  "quota_bandwidth",
  "reseller_suspended",
  "not_found",
]);

export type PackageError = { field?: PackageField; message: string };

export function resellerPackageError(err: unknown, t: TFunction): PackageError {
  const data =
    err && typeof err === "object" && "response" in err
      ? (
          err as {
            response?: {
              data?: { error?: string; field?: string; detail?: string; users?: number };
            };
          }
        ).response?.data
      : undefined;
  const code = data?.error ?? "";
  if (nameCodes.has(code))
    return { field: "name", message: t(`customers.packages.errors.${code}`) };
  // The field name comes from the server: use it only when it is one of ours.
  const field = EDITABLE_FIELDS.find((name) => name === data?.field);
  if (fieldCodes.has(code))
    return { field, message: t(`customers.packages.errors.${code}`) };
  if (messageCodes.has(code))
    return {
      message: t(`customers.packages.errors.${code}`, { users: data?.users ?? 0 }),
    };
  return {
    message:
      data?.detail || getApiErrorMessage(err) || t("customers.action_failed"),
  };
}

export function useResellerPackages(enabled = true) {
  return useQuery({
    queryKey: RESELLER_PACKAGES_KEY,
    queryFn: async () =>
      (await apiClient.get<{ data?: ResellerPackage[] }>(`/${RESELLER_PACKAGES}`))
        .data.data ?? [],
    enabled,
  });
}

export function useResellerPackageMutations() {
  const queryClient = useQueryClient();
  // A package change moves customers' limits and the reseller's allocation.
  const onSuccess = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: RESELLER_PACKAGES_KEY }),
      queryClient.invalidateQueries({ queryKey: RESELLER_OVERVIEW_KEY }),
      queryClient.invalidateQueries({ queryKey: ["list", RESELLER_CUSTOMERS] }),
    ]);
  const create = useMutation({
    mutationFn: async (body: CreatePackageInput) =>
      (await apiClient.post<ResellerPackage>(`/${RESELLER_PACKAGES}`, body)).data,
    onSuccess,
  });
  const update = useMutation({
    mutationFn: async ({ id, body }: { id: string; body: Partial<PackageFields> }) =>
      (await apiClient.patch<ResellerPackage>(`/${RESELLER_PACKAGES}/${id}`, body))
        .data,
    onSuccess,
  });
  const remove = useMutation({
    mutationFn: async (id: string) => {
      await apiClient.delete(`/${RESELLER_PACKAGES}/${id}`);
    },
    onSuccess,
  });
  return { create, update, remove };
}
