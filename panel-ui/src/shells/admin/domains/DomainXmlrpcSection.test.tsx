// DomainXmlrpcSection.test.tsx — the admin's per-domain xmlrpc.php block shows
// the agent's state and flips it with one PUT.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn() },
}));

import { apiClient } from "../../../apiClient";
import { DomainXmlrpcSection } from "./DomainXmlrpcSection";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  put: ReturnType<typeof vi.fn>;
};

beforeEach(() => {
  vi.clearAllMocks();
  mocked.get.mockResolvedValue({ data: { domain_id: "d1", domain_name: "shop.example", blocked: false } });
  mocked.put.mockResolvedValue({ data: { domain_id: "d1", domain_name: "shop.example", blocked: true } });
});

function renderSection() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <DomainXmlrpcSection domainId="d1" />
      </App>
    </QueryClientProvider>,
  );
}

describe("DomainXmlrpcSection", () => {
  it("shows the current state and blocks with one PUT", async () => {
    renderSection();
    expect(await screen.findByText("Allowed")).toBeTruthy();
    expect(mocked.get).toHaveBeenCalledWith("/domains/d1/xmlrpc");

    fireEvent.click(screen.getByRole("switch", { name: "Block xmlrpc.php" }));
    await waitFor(() => expect(mocked.put).toHaveBeenCalledWith("/domains/d1/xmlrpc", { blocked: true }));
    expect(await screen.findByText("Blocked")).toBeTruthy();
  });

  it("says so when the state can't be read", async () => {
    mocked.get.mockRejectedValue(new Error("agent down"));
    renderSection();
    expect(await screen.findByText("Could not read the xmlrpc.php setting.")).toBeTruthy();
    expect(screen.queryByRole("switch")).toBeNull();
  });
});
