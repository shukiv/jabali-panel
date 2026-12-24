// The Admin Backups page polls every 8 s (3 s while jobs run). A poll must
// refresh the rows quietly: the table may not fade to a spinner each time.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { act, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { AdminBackupsPage } from "./AdminBackupsPage";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));
const toast = vi.hoisted(() => ({ error: vi.fn() }));
vi.mock("../../../lib/feedback", () => ({
  feedback: {
    modal: { confirm: vi.fn() },
    message: { success: vi.fn(), error: toast.error, warning: vi.fn(), info: vi.fn() },
  },
}));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { apiClient } from "../../../apiClient";

const get = apiClient.get as unknown as ReturnType<typeof vi.fn>;

const manualJob = {
  id: "m1",
  user_id: "u1",
  kind: "account_backup",
  content: "full",
  status: "succeeded",
  systemd_unit: "backup-m1.service",
  snapshot_id: "snap-m1",
  bytes_added: 100,
  bytes_total: 100,
  created_at: "2026-08-24T00:00:00Z",
};
const runsBody = { data: { data: [], manual: [manualJob], total: 0, manual_total: 1 } };

const spinning = () => document.querySelectorAll(".ant-spin-spinning").length;

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  toast.error.mockReset();
  get.mockReset();
});
afterEach(() => vi.useRealTimers());

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <App>
          <AdminBackupsPage />
        </App>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("AdminBackupsPage polling", () => {
  it("refreshes in the background without the table spinner and keeps the rows", async () => {
    let runsCalls = 0;
    get.mockImplementation((url: string) => {
      if (url.startsWith("/admin/backup-runs")) {
        runsCalls += 1;
        // The first load resolves; every later poll stays pending.
        return runsCalls === 1 ? Promise.resolve(runsBody) : new Promise(() => {});
      }
      return Promise.resolve({ data: { data: [], total: 0 } });
    });
    renderPage();
    expect(await screen.findByText("manual")).toBeTruthy(); // the first load's row
    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(spinning()).toBe(0);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(8100);
    });
    expect(runsCalls).toBeGreaterThanOrEqual(2); // the poll fired and is still pending
    expect(spinning()).toBe(0);
    expect(screen.getByText("manual")).toBeTruthy(); // the row is still shown
  });

  it("does not toast when a background poll fails", async () => {
    let runsCalls = 0;
    get.mockImplementation((url: string) => {
      if (url.startsWith("/admin/backup-runs")) {
        runsCalls += 1;
        return runsCalls === 1 ? Promise.resolve(runsBody) : Promise.reject(new Error("net"));
      }
      return Promise.resolve({ data: { data: [], total: 0 } });
    });
    renderPage();
    await vi.waitFor(() => expect(runsCalls).toBe(1));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(8100);
    });
    expect(runsCalls).toBeGreaterThanOrEqual(2);
    expect(toast.error).not.toHaveBeenCalled();
  });
});
