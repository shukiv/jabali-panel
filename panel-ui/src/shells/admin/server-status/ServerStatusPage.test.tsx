// The public demo API sends only services and queues, so the page says so and
// drops the cards that would sit empty. Only the build flag decides: a real
// server with a failed host read keeps its cards.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { App } from "antd";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { ServerStatusPage } from "./ServerStatusPage";

// The same demo-shaped envelope with and without the flag.
vi.mock("../../../hooks/useServerStatus", () => ({
  useServerStatus: () => ({
    data: {
      as_of: "2027-01-02T00:00:00Z",
      services: { services: [] },
      queues: { notifications_queue: 0, notifications_dlq: 0, notifications_pending: 0 },
      alerts: [],
    },
  }),
}));

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(() => new Promise(() => {})), post: vi.fn() },
}));

const renderPage = () =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <App>
        <MemoryRouter>
          <ServerStatusPage />
        </MemoryRouter>
      </App>
    </QueryClientProvider>,
  );

const NOTICE = "Host details are hidden on the public demo";
const HIDDEN = ["CPU", "Memory", "Disks", "Network", "System Information", "User slices", "Processes", "Speed Test"];

// Card titles carry an icon, so match the title element by its text.
const cardTitles = (c: HTMLElement) =>
  Array.from(c.querySelectorAll(".ant-card-head-title"), (e) => e.textContent?.trim() ?? "");

describe("ServerStatusPage on the public demo", () => {
  afterEach(() => {
    vi.unstubAllEnvs();
  });

  it("shows the notice and only the cards with data", () => {
    vi.stubEnv("VITE_DEMO", "1");
    const { container } = renderPage();
    expect(screen.getByText(NOTICE)).toBeInTheDocument();
    const titles = cardTitles(container);
    for (const name of HIDDEN) {
      expect(titles.filter((title) => title.startsWith(name))).toEqual([]);
    }
    expect(titles.length).toBeGreaterThan(0);
    expect(screen.getByRole("button", { name: /reboot server/i })).toBeInTheDocument();
  });

  it("keeps every card and no notice in a normal build", () => {
    vi.stubEnv("VITE_DEMO", "");
    const { container } = renderPage();
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument();
    const titles = cardTitles(container);
    for (const name of HIDDEN) {
      expect(titles.some((title) => title.startsWith(name)), name).toBe(true);
    }
  });
});
