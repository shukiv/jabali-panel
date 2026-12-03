// DomainPHPDedicatedSection.test.tsx — the admin's dedicated PHP master card
// shows the server's state and saves the switch and CPU cap with one PUT, and
// surfaces the API's 422 reason.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn() },
}));
vi.mock("../../../lib/feedback", () => ({
  feedback: { message: { success: vi.fn(), error: vi.fn() } },
}));

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";
import { DomainPHPDedicatedSection } from "./DomainPHPDedicatedSection";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  put: ReturnType<typeof vi.fn>;
};

const state = {
  enabled: false,
  cpu_quota_percent: null,
  cpu_default: 100,
  cpu_max: 10000,
  socket_ready: false,
  accepted: false,
  workers_left: 20,
};

beforeEach(() => {
  vi.clearAllMocks();
  mocked.get.mockResolvedValue({ data: state });
  mocked.put.mockResolvedValue({ data: { enabled: true, cpu_quota_percent: null } });
});

function renderSection() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <DomainPHPDedicatedSection domainId="d1" />
      </App>
    </QueryClientProvider>,
  );
}

describe("DomainPHPDedicatedSection", () => {
  it("shows the switch, the workers left and whether the master runs", async () => {
    renderSection();
    expect(await screen.findByText("Dedicated PHP master")).toBeTruthy();
    expect(mocked.get).toHaveBeenCalledWith("/admin/domains/d1/php-dedicated");
    expect(await screen.findByText(/Workers left for the account's other sites: 20/)).toBeTruthy();
    expect(screen.getByText(/not running/)).toBeTruthy();
    expect(screen.getByPlaceholderText("100")).toBeTruthy();
  });

  it("saves the switch with the CPU cap in one PUT", async () => {
    renderSection();
    fireEvent.click(await screen.findByRole("switch", { name: "Dedicated PHP master" }));
    fireEvent.change(screen.getByPlaceholderText("100"), { target: { value: "25" } });
    fireEvent.click(screen.getByRole("button", { name: "Save dedicated PHP master" }));
    await waitFor(() =>
      expect(mocked.put).toHaveBeenCalledWith("/admin/domains/d1/php-dedicated", {
        enabled: true,
        cpu_quota_percent: 25,
      }),
    );
    await waitFor(() => expect(feedback.message.success).toHaveBeenCalled());
  });

  it("shows the reason when the API refuses (422)", async () => {
    mocked.put.mockRejectedValue({
      response: { status: 422, data: { error: "no_room", detail: "no room for a dedicated PHP master" } },
    });
    renderSection();
    fireEvent.click(await screen.findByRole("switch", { name: "Dedicated PHP master" }));
    fireEvent.click(screen.getByRole("button", { name: "Save dedicated PHP master" }));
    await waitFor(() =>
      expect(feedback.message.error).toHaveBeenCalledWith(
        expect.stringContaining("no room for a dedicated PHP master"),
      ),
    );
  });
});
