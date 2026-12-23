// C3 — ContainAccountDrawer: what is sent to contain/release, and how errors
// and warnings show. Only apiClient is mocked.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App } from "antd";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({ apiClient: { get: vi.fn(), post: vi.fn() } }));
import { apiClient } from "../../../apiClient";
import type { AccountContainment } from "../../../hooks/useAccountContainment";
import { ContainAccountDrawer } from "./ContainAccountDrawer";

const mocked = apiClient as unknown as { get: ReturnType<typeof vi.fn>; post: ReturnType<typeof vi.fn> };

const ROW: AccountContainment = {
  user_id: "u1",
  reason: "webshell found",
  contained_by: "admin1",
  source: "manual",
  malware_event_id: "e9",
  malware_quarantine_id: null,
  egress: true,
  cron: false,
  mail: true,
  site_offline: false,
  docker: false,
  contained_at: "2026-12-01T10:00:00Z",
  updated_at: "2026-12-01T10:00:00Z",
};

function serve(containment: AccountContainment | null) {
  mocked.get.mockImplementation(async (url: string) => {
    if (url === "/admin/users/u1/containment") return { data: { containment } };
    if (url === "/admin/docker-apps") return { data: { items: [] } };
    throw new Error(`unexpected GET ${url}`);
  });
}

function renderDrawer(props: { malwareEventId?: string; malwareQuarantineId?: string } = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <App>
        <ContainAccountDrawer userId="u1" userLabel="alice" open onClose={() => {}} {...props} />
      </App>
    </QueryClientProvider>,
  );
}

const box = (name: RegExp) => screen.getByRole("checkbox", { name });

beforeEach(() => {
  mocked.get.mockReset();
  mocked.post.mockReset();
});
afterEach(cleanup);

describe("ContainAccountDrawer — not contained", () => {
  it("submits the reason and exactly the ticked effects with the malware ids", async () => {
    serve(null);
    mocked.post.mockResolvedValue({ data: { containment: { ...ROW }, warnings: [] } });
    renderDrawer({ malwareEventId: "e1", malwareQuarantineId: "q1" });

    const reason = await screen.findByPlaceholderText("Why is this account being contained?");
    fireEvent.change(reason, { target: { value: "  webshell  " } });
    fireEvent.click(box(/Hold outgoing mail/)); // default on → off
    fireEvent.click(box(/Take sites offline/)); // default off → on
    fireEvent.click(screen.getByRole("button", { name: /Contain account/ }));

    await waitFor(() => expect(mocked.post).toHaveBeenCalledTimes(1));
    expect(mocked.post).toHaveBeenCalledWith("/admin/users/u1/contain", {
      reason: "webshell",
      effects: { egress: true, cron: true, mail: false, site_offline: true, docker: false },
      malware_event_id: "e1",
      malware_quarantine_id: "q1",
    });
  });

  it("shows the API detail of a 422", async () => {
    serve(null);
    mocked.post.mockRejectedValue(
      Object.assign(new Error("Request failed"), {
        isAxiosError: true,
        response: { status: 422, data: { detail: "reason is required" } },
      }),
    );
    renderDrawer();

    fireEvent.change(await screen.findByPlaceholderText("Why is this account being contained?"), {
      target: { value: "x" },
    });
    fireEvent.click(screen.getByRole("button", { name: /Contain account/ }));

    expect(await screen.findByText("reason is required")).toBeInTheDocument();
  });
});

describe("ContainAccountDrawer — contained", () => {
  it("lists the effects that are on; release with none ticked sends no effects", async () => {
    serve(ROW);
    mocked.post.mockResolvedValue({ data: { released: true, containment: null, warnings: [] } });
    renderDrawer();

    expect(await screen.findByText("webshell found")).toBeInTheDocument();
    expect(screen.getAllByText("Block outbound traffic").length).toBeGreaterThan(0);

    fireEvent.click(screen.getByRole("button", { name: "Release" }));
    const confirm = await screen.findAllByRole("button", { name: "Release" });
    fireEvent.click(confirm[confirm.length - 1]);

    await waitFor(() => expect(mocked.post).toHaveBeenCalledTimes(1));
    expect(mocked.post).toHaveBeenCalledWith("/admin/users/u1/release", {});
  });

  it("release with one effect ticked sends only that one", async () => {
    serve(ROW);
    mocked.post.mockResolvedValue({ data: { released: false, containment: ROW, warnings: [] } });
    renderDrawer();

    await screen.findByText("webshell found");
    fireEvent.click(box(/Hold outgoing mail/));
    fireEvent.click(screen.getByRole("button", { name: "Release" }));
    const confirm = await screen.findAllByRole("button", { name: "Release" });
    fireEvent.click(confirm[confirm.length - 1]);

    await waitFor(() => expect(mocked.post).toHaveBeenCalledTimes(1));
    expect(mocked.post).toHaveBeenCalledWith("/admin/users/u1/release", { effects: { mail: true } });
  });

  it("renders an apply_pending warning as an info alert", async () => {
    serve(ROW);
    mocked.post.mockResolvedValue({
      data: { released: true, containment: ROW, warnings: ["apply_pending: egress still applying"] },
    });
    renderDrawer();

    await screen.findByText("webshell found");
    fireEvent.click(screen.getByRole("button", { name: "Release" }));
    const confirm = await screen.findAllByRole("button", { name: "Release" });
    fireEvent.click(confirm[confirm.length - 1]);

    const note = await screen.findByText(/still being applied in the background/);
    expect(note.closest(".ant-alert")).toHaveClass("ant-alert-info");
  });

});

describe("ContainAccountDrawer — reopening", () => {
  it("starts fresh each time it opens", async () => {
    serve(null);
    mocked.post.mockResolvedValue({ data: { containment: { ...ROW }, warnings: ["apply_pending: egress still applying"] } });
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const tree = (open: boolean) => (
      <QueryClientProvider client={qc}>
        <App>
          <ContainAccountDrawer userId="u1" userLabel="alice" open={open} onClose={() => {}} />
        </App>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(true));

    fireEvent.change(await screen.findByPlaceholderText("Why is this account being contained?"), {
      target: { value: "webshell" },
    });
    fireEvent.click(screen.getByRole("button", { name: /Contain account/ }));
    expect(await screen.findByText(/still being applied in the background/)).toBeInTheDocument();

    rerender(tree(false));
    rerender(tree(true));

    expect(await screen.findByPlaceholderText("Why is this account being contained?")).toHaveValue("");
    expect(screen.queryByText(/still being applied in the background/)).not.toBeInTheDocument();
  });
});
