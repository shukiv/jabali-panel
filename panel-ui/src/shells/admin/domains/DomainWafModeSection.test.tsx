// DomainWafModeSection.test.tsx — the admin's per-domain WAF detection-only
// switch asks before lowering protection and shows an apply failure.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn() },
}));

import { apiClient } from "../../../apiClient";
import { DomainWafModeSection } from "./DomainWafModeSection";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  put: ReturnType<typeof vi.fn>;
};

const body = (detect: boolean) => ({
  domain_id: "d1",
  domain_name: "shop.example",
  detect,
  hosts: ["shop.example", "www.shop.example"],
});

beforeEach(() => {
  vi.clearAllMocks();
  mocked.get.mockResolvedValue({ data: body(false) });
  mocked.put.mockResolvedValue({ data: body(true) });
});

function renderSection() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <DomainWafModeSection domainId="d1" />
      </App>
    </QueryClientProvider>,
  );
}

describe("DomainWafModeSection", () => {
  it("shows the state and confirms before turning detection-only on", async () => {
    renderSection();
    expect(await screen.findByText("Blocking")).toBeTruthy();
    expect(mocked.get).toHaveBeenCalledWith("/domains/d1/waf-mode");

    fireEvent.click(screen.getByRole("switch", { name: "WAF detection-only" }));
    fireEvent.click(await screen.findByRole("button", { name: "Turn on" }));

    await waitFor(() => expect(mocked.put).toHaveBeenCalledWith("/domains/d1/waf-mode", { detect: true }));
    expect(await screen.findByText("Detection-only")).toBeTruthy();
  });

  it("turning protection back on needs no confirmation", async () => {
    mocked.get.mockResolvedValue({ data: body(true) });
    mocked.put.mockResolvedValue({ data: body(false) });
    renderSection();
    expect(await screen.findByText("Detection-only")).toBeTruthy();

    fireEvent.click(screen.getByRole("switch", { name: "WAF detection-only" }));
    await waitFor(() => expect(mocked.put).toHaveBeenCalledWith("/domains/d1/waf-mode", { detect: false }));
    expect(await screen.findByText("Blocking")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Turn on" })).toBeNull();
  });

  it("shows the server message in an Alert when the apply fails", async () => {
    mocked.put.mockRejectedValue({
      response: { status: 502, data: { error: "appsec_apply_failed", message: "crowdsec reload failed" } },
    });
    renderSection();
    expect(await screen.findByText("Blocking")).toBeTruthy();

    fireEvent.click(screen.getByRole("switch", { name: "WAF detection-only" }));
    fireEvent.click(await screen.findByRole("button", { name: "Turn on" }));

    expect(await screen.findByText("crowdsec reload failed")).toBeTruthy();
    expect(screen.getByText("Blocking")).toBeTruthy();
  });

  it("says the setting is saved when CrowdSec is not installed", async () => {
    mocked.put.mockResolvedValue({ data: { ...body(true), applied: { changed: false, reloaded: false, skipped: "not installed" } } });
    renderSection();
    fireEvent.click(await screen.findByRole("switch", { name: "WAF detection-only" }));
    fireEvent.click(await screen.findByRole("button", { name: "Turn on" }));

    expect(
      await screen.findByText("CrowdSec is not installed on this server: the setting is saved and applies once it is."),
    ).toBeTruthy();
  });
});