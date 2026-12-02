// UserLogsPage.test.tsx — GH #2381. The tenant's Logs page had the same
// first-20 limit as the admin's: a domain past the first page was missing,
// and a ?domain= link to it showed the wrong list.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({ apiClient: { get: vi.fn() } }));
vi.mock("../activity/AccountActivity", () => ({ AccountActivity: () => null }));

import { apiClient } from "../../../apiClient";
import { UserLogsPage } from "./UserLogsPage";

const get = (apiClient as unknown as { get: ReturnType<typeof vi.fn> }).get;

let wafResponse: {
  data: { time: string; host: string; path: string; rules: { id: string; message: string }[]; action: string }[];
  detect_hosts: string[];
  scan_capped: boolean;
} = { data: [], detect_hosts: [], scan_capped: false };
let wafError = false;

const DOMAINS = Array.from({ length: 230 }, (_, i) => ({
  id: `d${i + 1}`,
  name: `site${String(i + 1).padStart(3, "0")}.example`,
}));

beforeEach(() => {
  vi.clearAllMocks();
  wafResponse = { data: [], detect_hosts: [], scan_capped: false };
  wafError = false;
  get.mockImplementation(async (url: string) => {
    const u = new URL(url, "http://panel.test");
    if (u.pathname === "/logs/waf-blocks") {
      if (wafError) throw new Error("WAF log unavailable");
      return { data: { ...wafResponse, total: wafResponse.data.length, page: 1, page_size: wafResponse.data.length, since_hours: 168 } };
    }
    const page = Number(u.searchParams.get("page") ?? 1);
    const size = Math.min(Number(u.searchParams.get("page_size") ?? 20), 200);
    const start = (page - 1) * size;
    return { data: { data: DOMAINS.slice(start, start + size), total: DOMAINS.length, page, page_size: size } };
  });
});

function Location() { return <span data-testid="location">{useLocation().search}</span>; }

function renderAt(path: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={qc}>
        <App>
          <Location />
          <UserLogsPage />
        </App>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

describe("UserLogsPage (GH #2381)", () => {
  it("a ?domain= link opens a domain past the first page", async () => {
    renderAt("/logs?domain=d230");
    expect(await screen.findByText("site230.example")).toBeTruthy();
    await waitFor(() => expect(screen.queryByText("site001.example")).toBeNull());
  });
});


describe("UserLogsPage WAF blocks", () => {
  it("opens a third tab and keeps its key in the URL", async () => {
    renderAt("/logs");
    const tab = screen.getByText("WAF blocks");
    expect(tab.closest('[role="tab"]')).toBeTruthy();
    fireEvent.click(tab);
    expect(await screen.findByText("No recent blocked requests.")).toBeTruthy();
    expect(screen.getByTestId("location").textContent).toBe("?tab=waf");
    expect(get.mock.calls.filter(([url]) => String(url).startsWith("/logs/waf-blocks"))).toHaveLength(1);
  });

  it("shows the detect-mode explanation", async () => {
    wafResponse.detect_hosts = ["site001.example"];
    renderAt("/logs?tab=waf");
    expect(await screen.findByText("Detection-only is on for site001.example: requests that match the WAF's general rules are not blocked, so they don't appear here. Blocks from virtual patches still apply and still appear.")).toBeTruthy();
    expect(screen.queryByRole("switch")).toBeNull();
  });

  it("explains capped retention without promising seven days", async () => {
    wafResponse.scan_capped = true;
    renderAt("/logs?tab=waf");
    expect(await screen.findByText("This server keeps only its most recent WAF events, so older blocks may be missing.")).toBeTruthy();
    expect(screen.getByText("No blocked requests found in the server's recent WAF events.")).toBeTruthy();
    expect(screen.queryByText("No recent blocked requests.")).toBeNull();
  });

  it("shows an error instead of a no-blocks state when reading fails", async () => {
    wafError = true;
    renderAt("/logs?tab=waf");
    expect(await screen.findByText("Couldn't read the WAF log right now. Try again in a minute.")).toBeTruthy();
    expect(screen.queryByText("No recent blocked requests.")).toBeNull();
  });

  it("pages and searches paths and rules locally without another scan", async () => {
    wafResponse.data = Array.from({ length: 25 }, (_, i) => ({
      time: "2026-12-01T17:00:00Z", host: "site001.example", path: `/path-${i}`,
      rules: [{ id: String(942100 + i), message: `Rule message ${i}` }], action: "blocked",
    }));
    renderAt("/logs?tab=waf");
    expect(await screen.findByText("/path-0")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Page 2" }));
    expect(await screen.findByText("/path-24")).toBeTruthy();
    expect(screen.queryByText("/path-0")).toBeNull();
    const search = screen.getByPlaceholderText("Search paths or rules…");
    for (const [value, path] of [["/path-3", "/path-3"], ["942104", "/path-4"], ["Rule message 5", "/path-5"]]) {
      fireEvent.change(search, { target: { value } });
      await waitFor(() => expect(screen.getByText(path)).toBeTruthy());
      expect(screen.queryByText("/path-24")).toBeNull();
    }
    expect(get.mock.calls.filter(([url]) => String(url).startsWith("/logs/waf-blocks"))).toHaveLength(1);
  });
});
