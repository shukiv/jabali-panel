// GH #2998: the admin backups list selects manual backups, deletes them in one
// bulk call, and shows a "Deleting…" tag (last error on hover, no Download,
// Restore or Delete) on a backup that waits for the background delete.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { AdminBackupsPage } from "./AdminBackupsPage";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

vi.mock("../../../lib/feedback", () => ({
  feedback: {
    modal: { confirm: (o: { onOk?: () => void }) => o.onOk?.() },
    message: { success: vi.fn(), error: vi.fn(), warning: vi.fn(), info: vi.fn() },
  },
}));

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  put: ReturnType<typeof vi.fn>;
  post: ReturnType<typeof vi.fn>;
  delete: ReturnType<typeof vi.fn>;
};

function job(id: string, status: string, extra: Record<string, unknown> = {}) {
  return {
    id,
    user_id: "u1",
    kind: "account_backup",
    content: "full",
    status,
    systemd_unit: `backup-${id}.service`,
    snapshot_id: `snap-${id}`,
    bytes_added: 100,
    bytes_total: 100,
    created_at: "2026-08-24T00:00:00Z",
    ...extra,
  };
}

const RUN = {
  run_id: "run1",
  schedule_id: "sched1",
  has_accounts: true,
  accounts: 2,
  kind: "account_backup",
  content: "full",
  total: 2,
  succeeded: 2,
  failed: 0,
  running: 0,
  queued: 0,
  cancelled: 0,
  partial: 0,
  bytes_added: 200,
  bytes_total: 200,
  started_at: "2026-08-25T00:00:00Z",
  latest_updated: "2026-08-25T00:00:00Z",
};

function mockData(manual: unknown[]) {
  mocked.get.mockReset().mockImplementation((url: string) => {
    if (url.startsWith("/admin/backup-runs")) {
      return Promise.resolve({
        data: { data: [RUN], manual, total: 1, manual_total: manual.length },
      });
    }
    if (url.startsWith("/users")) {
      return Promise.resolve({ data: { data: [{ id: "u1", username: "alice", email: "a@x" }], total: 1 } });
    }
    if (url.startsWith("/admin/backup-destinations")) {
      return Promise.resolve({ data: { data: [], total: 0 } });
    }
    return Promise.resolve({ data: { data: [] } });
  });
}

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

beforeEach(() => {
  mocked.put.mockReset().mockResolvedValue({ data: {} });
  mocked.post.mockReset().mockResolvedValue({ data: {} });
  mocked.delete.mockReset().mockResolvedValue({ data: { status: "ok" } });
});


describe("AdminBackupsPage bulk delete (GH #2998)", () => {
  it("selects manual backups, confirms once and posts the ids to /admin/backups/bulk-delete", async () => {
    mockData([job("m1", "succeeded"), job("m2", "failed"), job("m3", "running")]);
    mocked.post.mockResolvedValue({ data: { status: "ok", queued: 2, skipped_running: 0, already_pending: 0 } });
    renderPage();
    // [select-all, m1, m2, m3]: the run row has no checkbox; a running backup is not selectable.
    await waitFor(() => expect(screen.getAllByRole("checkbox").length).toBe(4));
    const boxes = screen.getAllByRole("checkbox");
    expect((boxes[3] as HTMLInputElement).disabled).toBe(true);
    fireEvent.click(boxes[1]);
    fireEvent.click(boxes[2]);

    fireEvent.click(await screen.findByText(/backupdelete\.delete_selected/));
    fireEvent.click(await screen.findByText("backupdelete.confirm_ok"));

    await waitFor(() => expect(mocked.post).toHaveBeenCalled());
    const [url, body] = mocked.post.mock.calls[0];
    expect(url).toBe("/admin/backups/bulk-delete");
    expect([...(body as { job_ids: string[] }).job_ids].sort()).toEqual(["m1", "m2"]);
    await waitFor(() => expect(feedback.message.success).toHaveBeenCalled());
  });

  it("shows Deleting… with the last error on a pending backup and no Download, Restore or Delete", async () => {
    mockData([job("p1", "succeeded", { delete_pending: true, delete_last_error: "repository is locked" })]);
    renderPage();
    expect(await screen.findByText("backupdelete.deleting")).toBeTruthy();
    fireEvent.mouseOver(screen.getByText("backupdelete.deleting"));
    expect(await screen.findByText("repository is locked")).toBeTruthy();
    const tr = screen.getByText("backupdelete.deleting").closest("tr") as HTMLElement;
    expect(within(tr).queryByText("Download")).toBeNull();
    expect(within(tr).queryByText("Restore")).toBeNull();
    expect(within(tr).queryByText("Delete")).toBeNull();
    const box = within(tr).getByRole("checkbox") as HTMLInputElement;
    expect(box.disabled).toBe(true);
  });

  it("single Delete answers 202 and says it was queued", async () => {
    mockData([job("m1", "failed")]);
    renderPage();
    fireEvent.click(await screen.findByText("Delete"));
    await waitFor(() => expect(mocked.delete).toHaveBeenCalledWith("/admin/backups/m1"));
    await waitFor(() => expect(feedback.message.success).toHaveBeenCalledWith("backupdelete.queued_single"));
  });
});
