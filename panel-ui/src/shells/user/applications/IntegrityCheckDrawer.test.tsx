// IntegrityCheckDrawer.test.tsx: the drawer against the wire shape of
// applications_integrity_test.go, with the real AntD Drawer/Table. Only
// apiClient is mocked.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { IntegrityCheckDrawer, visibleName } from "./IntegrityCheckDrawer";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), post: vi.fn() },
}));

import { apiClient } from "../../../apiClient";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  post: ReturnType<typeof vi.fn>;
};

function renderDrawer() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <IntegrityCheckDrawer install={{ id: "inst1", domain_name: "example.com", subdirectory: "" }} onClose={() => {}} />
      </App>
    </QueryClientProvider>,
  );
}

const doneRun = {
  run: {
    id: "run-1",
    state: "done",
    finished_at: "2026-12-20T10:00:00Z",
    result: { version: "6.8", core_status: "changed", core_checked: 2, core: [], plugins: [], mu_plugins: null, drop_ins: null, plugin_files: null, themes: null },
  },
};
const preview = {
  integrity_run_id: "run-1",
  checked_at: "2026-12-20T10:00:00Z",
  version: "6.8",
  locale: "",
  core_locale_fallback: false,
  files: [{ path: "wp-includes/x.php", issue: "modified" }, { path: "wp-admin/y.php", issue: "missing" }],
  skipped: [{ path: "wp-content/z.php", issue: "unexpected", reason: "unexpected" }],
  truncated: false,
  can_repair: true,
};

function mockRepairGets(options: { previewData?: typeof preview | { files: [] }; previewError?: unknown; repair?: unknown } = {}) {
  mocked.get.mockImplementation((url: string) => {
    if (url.endsWith("/integrity-check")) return Promise.resolve({ data: doneRun });
    if (url.endsWith("/integrity-repair/preview")) {
      return options.previewError ? Promise.reject(options.previewError) : Promise.resolve({ data: options.previewData ?? preview });
    }
    if (url.endsWith("/integrity-repair")) return Promise.resolve({ data: options.repair ?? { repair: null } });
    throw new Error(`Unexpected GET ${url}`);
  });
}

beforeEach(() => {
  vi.clearAllMocks();
});

afterEach(() => {
  vi.useRealTimers();
});

describe("IntegrityCheckDrawer", () => {
  it("shows that no check has run, and starts one", async () => {
    mocked.get.mockResolvedValue({ data: { run: null } });
    mocked.post.mockResolvedValue({ data: { run: { id: "r1", state: "running" } } });
    renderDrawer();

    await screen.findByText("No check has run yet");
    expect(mocked.get).toHaveBeenCalledWith("/applications/inst1/integrity-check");
    fireEvent.click(screen.getByRole("button", { name: "Run check" }));
    await waitFor(() => expect(mocked.post).toHaveBeenCalledWith("/applications/inst1/integrity-check"));
  });

  it("lists changed core files, plugin statuses and what checksums don't cover", async () => {
    mocked.get.mockResolvedValue({
      data: {
        run: {
          id: "r1",
          state: "done",
          finished_at: "2026-12-10T10:00:00Z",
          result: {
            version: "7.2",
            locale: "he_IL",
            core_status: "changed",
            core_locale_fallback: true,
            core_checked: 1890,
            core: [{ path: "wp-includes/x\u202egpj.php", issue: "unexpected" }],
            plugins: [
              { slug: "akismet", version: "5.7.2", source: "wordpress.org", status: "ok", checked: 34 },
              { slug: "paid-thing", version: "2.0", status: "unverified", reason: "not_on_wordpress_org", checked: 0 },
            ],
            mu_plugins: ["loader.php"],
            drop_ins: null,
            plugin_files: [],
            themes: ["twentytwentyfive"],
          },
        },
      },
    });
    renderDrawer();

    await screen.findByText("Some files differ from WordPress.org");
    expect(screen.getByText("wp-includes/x\\u202egpj.php")).toBeTruthy();
    expect(screen.getByText("Not part of WordPress")).toBeTruthy();
    expect(screen.getByText("34 files checked")).toBeTruthy();
    expect(screen.getByText(/WordPress.org has no checksums for this plugin and version/)).toBeTruthy();
    expect(screen.getByText("loader.php")).toBeTruthy();
    expect(screen.getByText("twentytwentyfive")).toBeTruthy();
    expect(screen.getByText(/compared with en_US/)).toBeTruthy();
  });

  it("says when plugins could not be verified, even with clean files", async () => {
    mocked.get.mockResolvedValue({
      data: {
        run: {
          id: "r1",
          state: "done",
          result: {
            version: "7.2",
            core_status: "ok",
            core_checked: 1890,
            core: [],
            plugins: [
              { slug: "akismet", version: "5.7.2", status: "ok", checked: 34 },
              { slug: "renamed", version: "9.9", status: "unverified", reason: "not_on_wordpress_org", checked: 0 },
            ],
            mu_plugins: null,
            drop_ins: null,
            plugin_files: null,
            themes: null,
          },
        },
      },
    });
    renderDrawer();
    await screen.findByText("WordPress and 1 plugin match WordPress.org");
    expect(screen.getByText(/1 plugin could not be verified/)).toBeTruthy();
  });

  it("shows why a check failed", async () => {
    mocked.get.mockResolvedValue({ data: { run: { id: "r1", state: "failed", error: "fetch the WordPress checksums from WordPress.org: timeout" } } });
    renderDrawer();
    await screen.findByText("The check failed");
    expect(screen.getByText(/WordPress.org: timeout/)).toBeTruthy();
  });
});

describe("visibleName", () => {
  it("escapes control and format characters only", () => {
    expect(visibleName("a\u202eb\x1b.php")).toBe("a\\u202eb\\u001b.php");
    expect(visibleName("עברית/plugin.php")).toBe("עברית/plugin.php");
  });
});

describe("IntegrityRepairSection", () => {
  it("shows the preview to an owner without a repair button", async () => {
    mockRepairGets({ previewData: { ...preview, can_repair: false } });
    renderDrawer();

    await screen.findByText("Repair core files", {}, { timeout: 5000 });
    expect(screen.getByText("wp-includes/x.php")).toBeTruthy();
    expect(screen.getByText("Only an administrator can repair core files. Ask your hosting provider.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Repair 2 files" })).toBeNull();
  });

  it("confirms an admin repair and posts the preview run ID", async () => {
    mockRepairGets();
    mocked.post.mockResolvedValue({ data: { repair: { id: "repair-1", state: "running" } } });
    renderDrawer();

    await screen.findByText("Repair core files", {}, { timeout: 5000 });
    fireEvent.click(await screen.findByRole("button", { name: "Repair 2 files" }, { timeout: 5000 }));
    const dialogs = await screen.findAllByRole("dialog", {}, { timeout: 5000 });
    const dialog = dialogs[dialogs.length - 1];
    fireEvent.click(within(dialog).getByRole("button", { name: "Repair files" }));
    await waitFor(() => expect(mocked.post).toHaveBeenCalledWith("/applications/inst1/integrity-repair", { integrity_run_id: "run-1" }), { timeout: 5000 });
  });

  it("shows a repair API error", async () => {
    mockRepairGets();
    mocked.post.mockRejectedValue(new Error("repair_admin_only"));
    renderDrawer();

    await screen.findByText("Repair core files", {}, { timeout: 5000 });
    fireEvent.click(await screen.findByRole("button", { name: "Repair 2 files" }, { timeout: 5000 }));
    const dialogs = await screen.findAllByRole("dialog", {}, { timeout: 5000 });
    const dialog = dialogs[dialogs.length - 1];
    fireEvent.click(within(dialog).getByRole("button", { name: "Repair files" }));
    await screen.findByText("repair_admin_only", {}, { timeout: 5000 });
  });

  it("polls a running repair and disables repair and check buttons", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let repairState: "running" | "done" = "running";
    mocked.get.mockImplementation((url: string) => {
      if (url.endsWith("/integrity-check")) return Promise.resolve({ data: doneRun });
      if (url.endsWith("/integrity-repair/preview")) return Promise.resolve({ data: preview });
      if (url.endsWith("/integrity-repair")) return Promise.resolve({ data: { repair: {
        id: "repair-1",
        state: repairState,
        started_at: "2026-12-20T10:00:00Z",
        ...(repairState === "done" ? { finished_at: "2026-12-20T10:01:00Z", result: { files: [], counts: { replaced: 0, created: 0, already_ok: 0, refused: 0 } } } : {}),
      } } });
      throw new Error(`Unexpected GET ${url}`);
    });
    renderDrawer();

    const repairButton = await screen.findByRole("button", { name: "Repair 2 files" }, { timeout: 5000 });
    await waitFor(() => {
      expect(repairButton).toBeDisabled();
      expect(screen.getByRole("button", { name: "Run check" })).toBeDisabled();
    }, { timeout: 5000 });
    const repairUrl = "/applications/inst1/integrity-repair";
    await waitFor(() => expect(mocked.get.mock.calls.filter(([url]) => url === repairUrl).length).toBeGreaterThanOrEqual(1), { timeout: 5000 });
    await vi.advanceTimersByTimeAsync(2100);
    await waitFor(() => expect(mocked.get.mock.calls.filter(([url]) => url === repairUrl).length).toBeGreaterThanOrEqual(2), { timeout: 5000 });

    repairState = "done";
    await vi.advanceTimersByTimeAsync(2100);
    await screen.findByText("Run the check again to confirm.", {}, { timeout: 5000 });
    const callsAfterDone = mocked.get.mock.calls.filter(([url]) => url === repairUrl).length;
    await vi.advanceTimersByTimeAsync(4200);
    expect(mocked.get.mock.calls.filter(([url]) => url === repairUrl)).toHaveLength(callsAfterDone);
  });

  it("shows completed counts and refused file reasons", async () => {
    mockRepairGets({ repair: { repair: { id: "repair-1", state: "done", started_at: "2026-12-20T10:00:00Z", result: {
      files: [{ path: "wp-admin/y.php", outcome: "refused", reason: "file changed during repair" }],
      counts: { replaced: 1, created: 0, already_ok: 0, refused: 1 },
    } } } });
    renderDrawer();

    await screen.findByText("Replaced: 1", {}, { timeout: 5000 });
    expect(screen.getByText("Not repaired: 1")).toBeTruthy();
    expect(screen.getByText("file changed during repair")).toBeTruthy();
    expect(screen.getByText("Run the check again to confirm.")).toBeTruthy();
  });

  it("shows files processed before a failed repair stopped", async () => {
    mockRepairGets({ repair: { repair: { id: "repair-1", state: "failed", error: "write failed", started_at: "2026-12-20T10:00:00Z", result: {
      files: [{ path: "wp-includes/processed.php", outcome: "replaced" }],
      counts: { replaced: 1, created: 0, already_ok: 0, refused: 0 },
    } } } });
    renderDrawer();

    await screen.findByText("The repair failed", {}, { timeout: 5000 });
    expect(screen.getByText("write failed")).toBeTruthy();
    expect(screen.getByText("These files were processed before the repair stopped.")).toBeTruthy();
    expect(screen.getByText("Replaced: 1")).toBeTruthy();
    expect(screen.getByText("wp-includes/processed.php")).toBeTruthy();
    expect(screen.getAllByText("Run the check again to confirm.")).toHaveLength(1);
  });

  it("shows only the failure alert when a failed repair has no result", async () => {
    mockRepairGets({ repair: { repair: { id: "repair-1", state: "failed", error: "repair was interrupted; run the check again", started_at: "2026-12-20T10:00:00Z" } } });
    renderDrawer();

    await screen.findByText("The repair failed", {}, { timeout: 5000 });
    expect(screen.getByText("repair was interrupted; run the check again")).toBeTruthy();
    expect(screen.queryByText("These files were processed before the repair stopped.")).toBeNull();
    expect(screen.queryByText(/Replaced:/)).toBeNull();
    expect(screen.queryByText("wp-includes/processed.php")).toBeNull();
  });

  it("hides a missing or empty preview and shows the truncated warning", async () => {
    const notFound = Object.assign(new Error("Not found"), { isAxiosError: true, response: { status: 404 } });
    mockRepairGets({ previewError: notFound });
    const { unmount } = render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}><App><IntegrityCheckDrawer install={{ id: "inst1" }} onClose={() => {}} /></App></QueryClientProvider>);
    await waitFor(() => expect(mocked.get).toHaveBeenCalledWith("/applications/inst1/integrity-repair/preview"), { timeout: 5000 });
    await screen.findByText("Some files differ from WordPress.org", {}, { timeout: 5000 });
    await act(async () => {});
    await waitFor(() => expect(screen.queryByText("Repair core files")).toBeNull(), { timeout: 5000 });
    unmount();

    mockRepairGets({ previewData: { ...preview, files: [] } });
    renderDrawer();
    await waitFor(() => expect(mocked.get).toHaveBeenCalledWith("/applications/inst1/integrity-repair/preview"), { timeout: 5000 });
    await screen.findByText("Some files differ from WordPress.org", {}, { timeout: 5000 });
    await act(async () => {});
    await waitFor(() => expect(screen.queryByText("Repair core files")).toBeNull(), { timeout: 5000 });
    vi.clearAllMocks();

    mockRepairGets({ previewData: { ...preview, truncated: true } });
    renderDrawer();
    expect(await screen.findByText("The check listed only part of the changes. Run the check again after the repair.", {}, { timeout: 5000 })).toBeTruthy();
  });
});
