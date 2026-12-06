// NodeVersionsCard — ADR-0182. The admin adds Node.js majors for apps; 22 is
// the server's own and can't be removed, and a major with apps on it can't be
// removed either.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() },
}));

const errorToast = vi.hoisted(() => vi.fn());
vi.mock("../../../lib/feedback", () => ({
  feedback: {
    message: { success: vi.fn(), error: errorToast, info: vi.fn(), warning: vi.fn() },
    modal: { success: vi.fn(), confirm: vi.fn() },
  },
}));

import { apiClient } from "../../../apiClient";
import { NodeVersionsCard, nodeOpFailed, nodeOpRunning } from "./NodeVersionsCard";

const mockGet = apiClient.get as ReturnType<typeof vi.fn>;
const mockPost = apiClient.post as ReturnType<typeof vi.fn>;

function list(opState = "inactive", opResult = "success") {
  return {
    data: {
      data: [
        { major: "22", system: true, installed: true, apps: 3 },
        { major: "24", installed: true, version: "24.30.0", apps: 2 },
        { major: "26", installed: false, apps: 0, last_error: "checksum mismatch" },
      ],
      op_state: opState,
      op_result: opResult,
    },
  };
}

function renderCard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <NodeVersionsCard />
    </QueryClientProvider>,
  );
}

function row(major: string): HTMLElement {
  const r = document.querySelector(`tr[data-row-key="${major}"]`);
  if (!r) throw new Error(`no row ${major}`);
  return r as HTMLElement;
}

beforeEach(() => {
  vi.clearAllMocks();
  mockGet.mockResolvedValue(list());
  mockPost.mockResolvedValue({ status: 202, data: { status: "started" } });
});

describe("NodeVersionsCard", () => {
  it("offers Install for a major not installed and nothing for 22", async () => {
    renderCard();
    await screen.findByText("24.30.0");
    expect(within(row("22")).queryByRole("button")).toBeNull();
    expect(within(row("26")).getByText("checksum mismatch")).toBeTruthy();
    fireEvent.click(within(row("26")).getByRole("button", { name: /install/i }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledWith("/admin/node-versions", { major: "26" }));
  });

  it("won't remove a major that apps run on", async () => {
    renderCard();
    await screen.findByText("24.30.0");
    const remove = within(row("24")).getByRole("button", { name: /remove/i }) as HTMLButtonElement;
    expect(remove.disabled).toBe(true);
  });

  it("disables every action while an install or update runs", async () => {
    mockGet.mockResolvedValue(list("activating", ""));
    renderCard();
    await screen.findByText("A Node.js install or update is running.");
    expect((within(row("26")).getByRole("button", { name: /install/i }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /update now/i }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("starts an update", async () => {
    renderCard();
    await screen.findByText("24.30.0");
    fireEvent.click(screen.getByRole("button", { name: /update now/i }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledWith("/admin/node-versions/update"));
  });

  it("shows the server's reason when a start is refused", async () => {
    mockPost.mockRejectedValue({ response: { status: 409, data: { error: "node_runtime_busy", detail: "a Node.js install or update is already running" } } });
    renderCard();
    await screen.findByText("24.30.0");
    fireEvent.click(screen.getByRole("button", { name: /update now/i }));
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("Update failed: a Node.js install or update is already running"));
  });
});

describe("NodeVersionsCard errors", () => {
  it("says when the list can't be loaded", async () => {
    mockGet.mockRejectedValue({ response: { status: 503, data: { error: "unavailable" } } });
    renderCard();
    await screen.findByText("Could not load the Node.js versions: unavailable");
  });
});

describe("op state", () => {
  it("reads systemd's states", () => {
    expect(nodeOpRunning("activating")).toBe(true);
    expect(nodeOpRunning("active")).toBe(true);
    expect(nodeOpRunning("inactive")).toBe(false);
    expect(nodeOpFailed("failed", "exit-code")).toBe(true);
    expect(nodeOpFailed("inactive", "success")).toBe(false);
    expect(nodeOpFailed("activating", "exit-code")).toBe(false);
    expect(nodeOpFailed(undefined, undefined)).toBe(false);
  });
});
