// Shared by the workers tests: a router over the mocked apiClient and a
// provider wrapper. Not a test file itself.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import type { ReactElement } from "react";
import { vi } from "vitest";

import type { Worker, WorkerStatus } from "../../../hooks/useWorkers";

export const api = { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() };

export const worker = (over: Partial<Worker> = {}): Worker => ({
  id: "w1",
  user_id: "u1",
  name: "queue",
  argv: ["node", "/home/u/app/worker.js"],
  workdir: "/home/u",
  env_names: ["A"],
  restart: "on-failure",
  restart_sec: 5,
  memory_max_mb: null,
  cpu_quota_pct: null,
  enabled: true,
  last_error: null,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
  ...over,
});

export const status = (over: Partial<WorkerStatus> = {}): WorkerStatus => ({
  job_id: "w1",
  active_state: "active",
  sub_state: "running",
  result: "success",
  n_restarts: 0,
  exec_main_status: 0,
  memory_current: 0,
  active_enter_timestamp: "",
  ...over,
});

export const apiError = (httpStatus: number, error: string, detail?: string) => ({
  response: { status: httpStatus, data: { error, ...(detail ? { detail } : {}) } },
});

export const renderWithClient = (ui: ReactElement) => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <App>{ui}</App>
    </QueryClientProvider>,
  );
};
