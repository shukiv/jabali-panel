// GH #2998: the tenant backup list selects rows, deletes them in one call and
// shows a "Deleting…" tag (with no Download/Restore/Delete) on a backup that
// waits for the background delete.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { MyProfileBackupCard } from "./MyProfileBackupCard";

vi.mock("../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

vi.mock("../../lib/feedback", () => ({
  feedback: {
    modal: { confirm: (o: { onOk?: () => void }) => o.onOk?.() },
    message: { success: vi.fn(), error: vi.fn(), warning: vi.fn(), info: vi.fn() },
  },
}));

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { apiClient } from "../../apiClient";
import { feedback } from "../../lib/feedback";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  post: ReturnType<typeof vi.fn>;
  delete: ReturnType<typeof vi.fn>;
};

function row(id: string, status: string, extra: Record<string, unknown> = {}) {
  return {
    id,
    kind: "account_backup",
    status,
    bytes_total: 100,
    bytes_added: 100,
    created_at: "2026-08-24T00:00:00Z",
    delete_pending: false,
    ...extra,
  };
}

function mockBackups(rows: unknown[]) {
  mocked.get.mockReset().mockImplementation((url: string) => {
    if (url.startsWith("/me/backups/exclusions")) return Promise.resolve({ data: { patterns: "" } });
    if (url.startsWith("/me/backups/destinations")) return Promise.resolve({ data: { data: [], allow_local: false } });
    if (url.startsWith("/me/backups")) return Promise.resolve({ data: { data: rows, total: rows.length } });
    return Promise.resolve({ data: { data: [] } });
  });
}

function renderCard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <MyProfileBackupCard />
      </App>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  mocked.post.mockReset().mockResolvedValue({ data: { status: "ok", queued: 2, skipped_running: 1, already_pending: 0 } });
  mocked.delete.mockReset().mockResolvedValue({ data: { status: "deleting" } });
  vi.mocked(feedback.message.success).mockClear();
});

describe("MyProfileBackupCard bulk delete (GH #2998)", () => {
  it("selects rows, confirms once and posts the ids to /me/backups/bulk-delete", async () => {
    mockBackups([row("b1", "succeeded"), row("b2", "failed"), row("b3", "running")]);
    renderCard();
    await waitFor(() => expect(screen.getAllByRole("checkbox").length).toBe(4));
    const boxes = screen.getAllByRole("checkbox");
    // [select-all, b1, b2, b3]: a running backup cannot be selected.
    expect((boxes[3] as HTMLInputElement).disabled).toBe(true);
    fireEvent.click(boxes[1]);
    fireEvent.click(boxes[2]);

    fireEvent.click(await screen.findByText(/backupdelete\.delete_selected/));
    const ok = await screen.findByText("backupdelete.confirm_ok");
    fireEvent.click(ok);

    await waitFor(() =>
      expect(mocked.post).toHaveBeenCalledWith("/me/backups/bulk-delete", { job_ids: ["b1", "b2"] }),
    );
    await waitFor(() => expect(feedback.message.success).toHaveBeenCalled());
  });

  it("posts only the selected ids that survived a refetch", async () => {
    mockBackups([row("b1", "succeeded"), row("b2", "failed")]);
    renderCard();
    await waitFor(() => expect(screen.getAllByRole("checkbox").length).toBe(3));
    fireEvent.click(screen.getAllByRole("checkbox")[1]);
    fireEvent.click(screen.getAllByRole("checkbox")[2]);
    await screen.findByText(/backupdelete\.delete_selected/);

    // The worker deleted b2: the refetch (a single Delete triggers it) returns b1 only.
    mockBackups([row("b1", "succeeded")]);
    fireEvent.click((await screen.findAllByText("Delete"))[0]);
    await waitFor(() => expect(screen.getAllByRole("checkbox").length).toBe(2));

    fireEvent.click(await screen.findByText(/backupdelete\.delete_selected/));
    fireEvent.click(await screen.findByText("backupdelete.confirm_ok"));
    await waitFor(() =>
      expect(mocked.post).toHaveBeenCalledWith("/me/backups/bulk-delete", { job_ids: ["b1"] }),
    );
  });

  it("shows Deleting… and no Download, Restore or Delete on a pending backup", async () => {
    mockBackups([row("p1", "succeeded", { delete_pending: true })]);
    renderCard();
    expect(await screen.findByText("backupdelete.deleting")).toBeTruthy();
    expect(screen.queryByText("Download")).toBeNull();
    expect(screen.queryByText("Restore")).toBeNull();
    expect(screen.queryByText("Delete")).toBeNull();
    expect(screen.queryByLabelText("More actions")).toBeNull();
    // Its checkbox is off: it is already being deleted.
    await waitFor(() => expect(screen.getAllByRole("checkbox").length).toBe(2));
    const boxes = screen.getAllByRole("checkbox");
    expect((boxes[1] as HTMLInputElement).disabled).toBe(true);
  });

  it("single Delete answers 202 and says it was queued", async () => {
    mockBackups([row("f1", "failed")]);
    renderCard();
    fireEvent.click(await screen.findByText("Delete"));
    await waitFor(() => expect(mocked.delete).toHaveBeenCalledWith("/me/backups/f1"));
    await waitFor(() => expect(feedback.message.success).toHaveBeenCalledWith("backupdelete.queued_single"));
  });
});

