import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { TFunction } from "i18next";

import { apiClient, getApiErrorMessage } from "../apiClient";
import { feedback } from "../lib/feedback";
import { useDeleteMutation, useGetQuery } from "./useQueries";

export const RESELLER_CUSTOMERS = "reseller/customers";
export const RESELLER_OVERVIEW_KEY = ["reseller", "overview"] as const;

type Quota = {
  max_accounts: number;
  max_disk_mb: number;
  max_bandwidth_mb: number;
};

export type CustomerPackage = {
  id: string;
  name: string;
  disk_quota_mb: number;
  bandwidth_quota_mb: number;
  max_domains: number;
  max_email_accounts: number;
  max_databases: number;
  max_database_users: number;
  max_ftp_accounts: number;
  max_background_workers: number;
  ssh_enabled: boolean;
  git_deploy_enabled: boolean;
  composer_enabled: boolean;
};

export const quotaLabel = (value: number) => (value === 0 ? "∞" : `${value} MB`);

export type ResellerOverview = {
  quota: Quota;
  allocated: { accounts: number; disk_mb: number; bandwidth_mb: number };
  allowed_packages: CustomerPackage[];
};

export type ResellerCustomer = {
  id: string;
  username: string | null;
  email: string;
  name_first: string;
  name_last: string;
  package_id: string | null;
  package_name: string;
  suspended: boolean;
  suspended_by_reseller: boolean;
  suspended_with_reseller: boolean;
  created_at: string;
};

export type ResellerCustomerDetail = ResellerCustomer & {
  usage?: {
    disk_used?: { bytes: number };
    current?: { bandwidth?: { used_mb?: number } };
  };
};

export type CreateCustomerInput = {
  email: string;
  username: string | null;
  password: string;
  name_first: string;
  name_last: string;
  package_id: string;
};

export type NamesInput = Pick<ResellerCustomer, "name_first" | "name_last">;

type ActionRequest = {
  id: string;
  path: string;
  method: "post" | "put";
  body?: unknown;
};

const translatedErrorCodes = new Set([
  "package_not_allowed",
  "reseller_quota_exceeded",
  "email_in_use",
  "customer_needs_package",
  "reseller_suspended",
  "suspended_by_admin",
  "username_taken",
  "email_taken",
  "customer_suspended",
]);

function responseError(err: unknown): { code?: string; detail?: string } {
  if (!err || typeof err !== "object" || !("response" in err)) return {};
  const response = (
    err as { response?: { data?: { error?: string; detail?: string } } }
  ).response;
  return { code: response?.data?.error, detail: response?.data?.detail };
}

export function resellerCustomerErrorMessage(
  err: unknown,
  t: TFunction,
): string {
  const { code, detail } = responseError(err);
  if (code === "reseller_quota_exceeded" && detail) return detail;
  if (code && translatedErrorCodes.has(code))
    return t(`customers.errors.${code}`);
  if (detail) return detail;
  return getApiErrorMessage(err) || t("customers.action_failed");
}

export function useResellerOverview(enabled = true) {
  return useQuery({
    queryKey: RESELLER_OVERVIEW_KEY,
    queryFn: async () =>
      (await apiClient.get<ResellerOverview>("/reseller/overview")).data,
    enabled,
  });
}

export function useResellerCustomerDetail(
  id: string | undefined,
  enabled = true,
) {
  return useGetQuery<ResellerCustomerDetail>({
    resource: RESELLER_CUSTOMERS,
    id,
    enabled,
  });
}

export function useResellerCustomerActions(t: TFunction) {
  const queryClient = useQueryClient();
  const deletion = useDeleteMutation({ resource: RESELLER_CUSTOMERS });
  const action = useMutation({
    mutationFn: async ({ id, path, method, body }: ActionRequest) =>
      (
        await apiClient.request({
          method,
          url: `/${RESELLER_CUSTOMERS}/${id}${path}`,
          data: body,
        })
      ).data,
    onSuccess: async (_data, { id }) => {
      await Promise.all([
        queryClient.invalidateQueries({
          queryKey: ["list", RESELLER_CUSTOMERS],
        }),
        queryClient.invalidateQueries({
          queryKey: ["one", RESELLER_CUSTOMERS, id],
        }),
        queryClient.invalidateQueries({ queryKey: RESELLER_OVERVIEW_KEY }),
      ]);
    },
  });

  const runAction = async <T>(
    request: ActionRequest,
    successKey: string,
  ): Promise<T | undefined> => {
    try {
      const result = (await action.mutateAsync(request)) as T;
      feedback.message.success(t(successKey));
      return result;
    } catch (err) {
      feedback.message.error(resellerCustomerErrorMessage(err, t));
      return undefined;
    }
  };

  const remove = async (id: string): Promise<boolean> => {
    try {
      await deletion.mutateAsync({ id });
      await queryClient.invalidateQueries({ queryKey: RESELLER_OVERVIEW_KEY });
      feedback.message.success(t("customers.deleted"));
      return true;
    } catch (err) {
      feedback.message.error(resellerCustomerErrorMessage(err, t));
      return false;
    }
  };

  const invalidateOverview = () =>
    queryClient.invalidateQueries({ queryKey: RESELLER_OVERVIEW_KEY });

  return {
    changePackage: (id: string, packageID: string) =>
      runAction(
        {
          id,
          method: "put",
          path: "/package",
          body: { package_id: packageID },
        },
        "customers.package_changed",
      ),
    suspend: (id: string) =>
      runAction(
        { id, method: "post", path: "/suspend" },
        "customers.suspended",
      ),
    unsuspend: (id: string) =>
      runAction(
        { id, method: "post", path: "/unsuspend" },
        "customers.unsuspended",
      ),
    resetTwoFactor: (id: string) =>
      runAction(
        { id, method: "post", path: "/2fa/reset" },
        "customers.reset_2fa_success",
      ),
    resetPassword: async (id: string): Promise<{ password: string } | undefined> => {
      try {
        const { data } = await apiClient.post<{ password: string }>(
          `/${RESELLER_CUSTOMERS}/${id}/password/reset`,
        );
        await Promise.all([
          queryClient.invalidateQueries({
            queryKey: ["list", RESELLER_CUSTOMERS],
          }),
          queryClient.invalidateQueries({
            queryKey: ["one", RESELLER_CUSTOMERS, id],
          }),
          queryClient.invalidateQueries({ queryKey: RESELLER_OVERVIEW_KEY }),
        ]);
        feedback.message.success(t("customers.password_reset"));
        return data;
      } catch (err) {
        feedback.message.error(resellerCustomerErrorMessage(err, t));
        return undefined;
      }
    },
    remove,
    invalidateOverview,
  };
}
