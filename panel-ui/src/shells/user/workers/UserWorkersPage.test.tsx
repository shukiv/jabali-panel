// UserWorkersPage (GH #2878 piece 3): status tag from /workers/status, the
// Enabled switch, and the SSH-access alert.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", async () => {
  const kit = await import("./testkit");
  return { apiClient: kit.api };
});

import { UserWorkersPage } from "./UserWorkersPage";
import { api, apiError, renderWithClient, status, worker } from "./testkit";

const serve = (rows: ReturnType<typeof worker>[], statuses: ReturnType<typeof status>[]) =>
  api.get.mockImplementation((url: string) => {
    if (url === "/workers/status") return Promise.resolve({ data: { workers: statuses } });
    if (url === "/workers") return Promise.resolve({ data: { data: rows, total: rows.length, page: 1, page_size: rows.length } });
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });

beforeEach(() => {
  for (const f of Object.values(api)) f.mockReset();
  api.patch.mockResolvedValue({ data: worker() });
});

describe("UserWorkersPage", () => {
  it("shows the state and restart count of a worker from /workers/status", async () => {
    serve([worker()], [status({ n_restarts: 3 })]);
    renderWithClient(<UserWorkersPage />);
    const row = (await screen.findByText("queue")).closest("tr") as HTMLElement;
    await within(row).findByText("running");
    expect(within(row).getByText("3")).toBeInTheDocument();
    expect(within(row).getByText(/node \/home\/u\/app\/worker\.js/)).toBeInTheDocument();
  });

  it("tells a restarting, a failed and a disabled worker apart", async () => {
    serve(
      [worker({ id: "a", name: "aa" }), worker({ id: "b", name: "bb" }), worker({ id: "c", name: "cc", enabled: false })],
      [
        status({ job_id: "a", active_state: "activating", sub_state: "auto-restart" }),
        status({ job_id: "b", active_state: "failed", sub_state: "failed" }),
      ],
    );
    renderWithClient(<UserWorkersPage />);
    const tag = async (name: string) => within((await screen.findByText(name)).closest("tr") as HTMLElement);
    await (await tag("aa")).findByText("restarting");
    await (await tag("bb")).findByText("failed");
    await (await tag("cc")).findByText("disabled");
  });

  it("shows a last error only when one is set", async () => {
    serve([worker({ last_error: "agent could not install the unit" })], [status()]);
    renderWithClient(<UserWorkersPage />);
    expect(await screen.findByText("agent could not install the unit")).toBeInTheDocument();
  });

  it("turns a worker off with PATCH {enabled:false}", async () => {
    serve([worker()], [status()]);
    renderWithClient(<UserWorkersPage />);
    const row = (await screen.findByText("queue")).closest("tr") as HTMLElement;
    fireEvent.click(within(row).getByRole("switch"));
    await waitFor(() => expect(api.patch).toHaveBeenCalledTimes(1));
    expect(api.patch.mock.calls[0]).toEqual(["/workers/w1", { enabled: false }]);
  });

  it("shows the SSH-access alert when the list answers shell_not_allowed", async () => {
    api.get.mockImplementation((url: string) =>
      url === "/workers"
        ? Promise.reject(apiError(403, "shell_not_allowed", "workerops: shell access is not allowed"))
        : Promise.resolve({ data: { workers: [] } }),
    );
    renderWithClient(<UserWorkersPage />);
    expect(await screen.findByText(/need SSH access in your hosting package/)).toBeInTheDocument();
    // The rest of the page stays.
    expect(screen.getByRole("button", { name: /Create worker/ })).toBeInTheDocument();
  });
});
