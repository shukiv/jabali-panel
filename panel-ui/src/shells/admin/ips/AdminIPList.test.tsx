import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { apiClient } from "../../../apiClient";
import { AdminIPList } from "./AdminIPList";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), delete: vi.fn() },
}));

vi.mock("../../../lib/feedback", () => ({
  feedback: { message: { success: vi.fn(), error: vi.fn() } },
}));

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  delete: ReturnType<typeof vi.fn>;
};

function renderList() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <AdminIPList />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("AdminIPList delete conflict", () => {
  beforeEach(() => {
    mocked.get.mockReset().mockResolvedValue({
      data: {
        data: [{
          id: 1,
          address: "192.0.2.1",
          family: "ipv4",
          label: "edge",
          is_default: false,
          is_bound: true,
          is_user_selectable: true,
          degraded: false,
          created_at: "2026-01-01T00:00:00Z",
          updated_at: "2026-01-01T00:00:00Z",
        }],
        total: 1,
      },
    });
    mocked.delete.mockReset().mockRejectedValue({
      response: {
        status: 409,
        data: {
          error: "ip_in_use",
          affected_domains: ["a.test", "b.test"],
          affected_count: 2,
        },
      },
    });
  });

  it("shows domains from the axios response body", async () => {
    renderList();
    const row = (await screen.findByText("192.0.2.1")).closest("tr");
    expect(row).not.toBeNull();

    fireEvent.click(within(row as HTMLElement).getByRole("button", { name: "More actions" }));
    fireEvent.click(await screen.findByText("Delete"));

    await waitFor(() => expect(mocked.delete).toHaveBeenCalledWith("/admin/ips/1"));
    expect(await screen.findByText("a.test")).toBeInTheDocument();
    expect(screen.getByText("b.test")).toBeInTheDocument();
    expect(screen.getByText("2", { selector: "strong" })).toBeInTheDocument();
  });
});
