// useWorkers.ts — tenant background workers (GH #2878). Wire shapes of
// panel-api/internal/api/workers.go. Ids go through encodeURIComponent.
//
//   GET    /workers              → list envelope (no env values)
//   GET    /workers/:id          → Worker with env values for the owner
//   POST   /workers              → 201 Worker
//   PATCH  /workers/:id          → Worker (env omitted = unchanged, {} = clear;
//                                  memory_max_mb / cpu_quota_pct 0 = no limit)
//   DELETE /workers/:id          → 204
//   POST   /workers/:id/restart  → {status}
//   GET    /workers/:id/logs     → {log}
//   GET    /workers/status       → {workers: WorkerStatus[]}
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../apiClient";
import { useListQuery } from "./useQueries";

export type WorkerRestart = "always" | "on-failure" | "no";

export interface Worker {
  id: string;
  user_id: string;
  name: string;
  argv: string[];
  workdir: string;
  env_names: string[];
  env?: Record<string, string>;
  restart: WorkerRestart;
  restart_sec: number;
  memory_max_mb: number | null;
  cpu_quota_pct: number | null;
  enabled: boolean;
  last_error: string | null;
  created_at: string;
  updated_at: string;
}

export interface WorkerStatus {
  job_id: string;
  active_state: string;
  sub_state: string;
  result: string;
  n_restarts: number;
  exec_main_status: number;
  memory_current: number;
  active_enter_timestamp: string;
}

export interface WorkerInput {
  name?: string;
  command?: string;
  workdir?: string;
  env?: Record<string, string>;
  restart?: WorkerRestart;
  restart_sec?: number;
  memory_max_mb?: number;
  cpu_quota_pct?: number;
  enabled?: boolean;
}

const RESOURCE = "workers";
const STATUS_KEY = ["workers", "status"];
const path = (id: string, suffix = "") => `/${RESOURCE}/${encodeURIComponent(id)}${suffix}`;

export const WORKER_STATUS_POLL_MS = 10_000;

export function useWorkers() {
  return useListQuery<Worker>({ resource: RESOURCE });
}

// useWorker reads one worker with its env values (the edit form's prefill).
export function useWorker(id: string | undefined) {
  return useQuery({
    queryKey: ["one", RESOURCE, id],
    queryFn: async () => (await apiClient.get<Worker>(path(id as string))).data,
    enabled: !!id,
    // The prefill must not change under a form that is open.
    staleTime: Infinity,
    gcTime: 0,
  });
}

// useWorkerStatuses polls systemd state while the page is mounted.
export function useWorkerStatuses() {
  return useQuery({
    queryKey: STATUS_KEY,
    queryFn: async () =>
      (await apiClient.get<{ workers: WorkerStatus[] }>(`/${RESOURCE}/status`)).data.workers ?? [],
    refetchInterval: WORKER_STATUS_POLL_MS,
  });
}

function useRefresh() {
  const qc = useQueryClient();
  return async (id?: string) => {
    await Promise.all([
      qc.invalidateQueries({ queryKey: ["list", RESOURCE] }),
      qc.invalidateQueries({ queryKey: STATUS_KEY }),
      id ? qc.invalidateQueries({ queryKey: ["one", RESOURCE, id] }) : Promise.resolve(),
    ]);
  };
}

export function useCreateWorker() {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (input: WorkerInput) => (await apiClient.post<Worker>(`/${RESOURCE}`, input)).data,
    onSuccess: () => refresh(),
  });
}

export function useUpdateWorker() {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async ({ id, input }: { id: string; input: WorkerInput }) =>
      (await apiClient.patch<Worker>(path(id), input)).data,
    onSuccess: (_d, { id }) => refresh(id),
  });
}

export function useDeleteWorker() {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (id: string) => {
      await apiClient.delete(path(id));
    },
    onSuccess: (_d, id) => refresh(id),
  });
}

export function useRestartWorker() {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (id: string) => (await apiClient.post<{ status: string }>(path(id, "/restart"))).data,
    onSuccess: () => refresh(),
  });
}

export const WORKER_LOG_LINES = 200;

export function useWorkerLogs(id: string | undefined) {
  return useQuery({
    queryKey: ["workers", "logs", id],
    queryFn: async () =>
      (await apiClient.get<{ log: string }>(path(id as string, `/logs?lines=${WORKER_LOG_LINES}`))).data.log ?? "",
    enabled: !!id,
    gcTime: 0,
  });
}
