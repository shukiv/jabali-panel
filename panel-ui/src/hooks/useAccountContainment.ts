// Admin account containment (C3): read one account's containment record, contain
// it (additive) and release it (all or some effects).
//   GET  /admin/users/:id/containment → {containment: Row | null}
//   POST /admin/users/:id/contain     → {containment, warnings}
//   POST /admin/users/:id/release     → {released, containment, warnings}
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../apiClient";

export type ContainmentEffect = "egress" | "cron" | "mail" | "site_offline" | "docker";

export const CONTAINMENT_EFFECTS: readonly ContainmentEffect[] = [
  "egress",
  "cron",
  "mail",
  "site_offline",
  "docker",
];

export type ContainmentEffects = Record<ContainmentEffect, boolean>;

export interface AccountContainment extends ContainmentEffects {
  user_id: string;
  reason: string;
  contained_by: string | null;
  source: "manual" | "auto";
  malware_event_id: string | null;
  malware_quarantine_id: string | null;
  contained_at: string;
  updated_at: string;
}

export interface ContainRequest {
  reason: string;
  effects: ContainmentEffects;
  malware_event_id?: string;
  malware_quarantine_id?: string;
}

export interface ContainResponse {
  containment: AccountContainment;
  warnings: string[];
}

export interface ReleaseResponse {
  released: boolean;
  containment: AccountContainment | null;
  warnings: string[];
}

export const containmentKey = (userId: string) => ["containment", userId] as const;

export function useAccountContainment(userId: string, enabled = true) {
  return useQuery({
    queryKey: containmentKey(userId),
    enabled: enabled && !!userId,
    queryFn: async () => {
      const { data } = await apiClient.get<{ containment: AccountContainment | null }>(
        `/admin/users/${encodeURIComponent(userId)}/containment`,
      );
      return data.containment;
    },
  });
}

function useRefresh(userId: string) {
  const qc = useQueryClient();
  return () =>
    Promise.all([
      qc.invalidateQueries({ queryKey: containmentKey(userId) }),
      qc.invalidateQueries({ queryKey: ["list", "users"] }),
    ]);
}

export function useContainAccount(userId: string) {
  const refresh = useRefresh(userId);
  return useMutation({
    mutationFn: async (body: ContainRequest) => {
      const { data } = await apiClient.post<ContainResponse>(`/admin/users/${encodeURIComponent(userId)}/contain`, body);
      return data;
    },
    onSuccess: refresh,
  });
}

// effects omitted = release every effect.
export function useReleaseAccount(userId: string) {
  const refresh = useRefresh(userId);
  return useMutation({
    mutationFn: async (effects?: Partial<ContainmentEffects>) => {
      const { data } = await apiClient.post<ReleaseResponse>(
        `/admin/users/${encodeURIComponent(userId)}/release`,
        effects ? { effects } : {},
      );
      return data;
    },
    onSuccess: refresh,
  });
}
