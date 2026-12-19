import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useNavigate } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { AdminMigrationDetailPage } from "./AdminMigrationDetailPage";

vi.mock("../../../apiClient", () => ({ apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));
import { apiClient } from "../../../apiClient";

const mocked = apiClient as unknown as { get: ReturnType<typeof vi.fn>; post: ReturnType<typeof vi.fn> };
type Listener = (event: Event) => void;
class FakeEventSource {
  static instances: FakeEventSource[] = [];
  static CLOSED = 2;
  listeners = new Map<string, Listener>();
  readyState = 1;
  constructor(_url: string, _options?: EventSourceInit) { FakeEventSource.instances.push(this); }
  addEventListener(name: string, listener: EventListenerOrEventListenerObject) { this.listeners.set(name, listener as Listener); }
  close() { this.readyState = FakeEventSource.CLOSED; }
  snapshot(snapshot: DetailResponse) {
    this.listeners.get("snapshot")?.({ data: JSON.stringify(snapshot) } as MessageEvent);
  }
}

type DetailResponse = {
  job: {
    id: string; source_kind: string; source_host: string; source_user: string;
    target_user_id: string | null; state: string; started_at: string; ended_at: string | null;
    manifest_json: string | null; last_error: string | null; created_at: string; updated_at: string;
  };
  stages: [];
};
const job = (id: string, state = "failed"): DetailResponse => ({
  job: { id, source_kind: "hestiacp", source_host: "source", source_user: id, target_user_id: null,
    state, started_at: "2026-01-01T00:00:00Z", ended_at: null, manifest_json: null,
    last_error: null, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" }, stages: [],
});

function Nav() {
  const navigate = useNavigate();
  return <button onClick={() => navigate("/jobs/job-b")}>Go to B</button>;
}
function renderPage(initial = "/jobs/job-a") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initial]}>
        <Nav />
        <Routes><Route path="/jobs/:id" element={<AdminMigrationDetailPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...view, client };
}

describe("AdminMigrationDetailPage", () => {
  beforeEach(() => {
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
    mocked.get.mockReset();
    mocked.post.mockReset().mockResolvedValue({ data: {} });
  });

  it("never shows or retries A on B's route while B is loading", async () => {
    let resolveB!: (response: { data: DetailResponse }) => void;
    mocked.get.mockImplementation((path: string) => path.endsWith("job-a")
      ? Promise.resolve({ data: job("job-a") })
      : new Promise((resolve) => { resolveB = resolve; }));
    const { client } = renderPage();
    await screen.findByRole("button", { name: "Retry (resume)" });
    act(() => FakeEventSource.instances[0].snapshot(job("job-a")));
    fireEvent.click(screen.getByText("Go to B"));
    await waitFor(() => expect(mocked.get).toHaveBeenCalledWith("/admin/migrations/job-b"));
    expect(client.getQueryData(["admin-migrations", "job-b"])).toBeUndefined();
    expect(screen.queryByRole("button", { name: "Retry (resume)" })).not.toBeInTheDocument();
    expect(mocked.post).not.toHaveBeenCalledWith("/admin/migrations/job-a/retry", expect.anything());
    resolveB({ data: job("job-b", "running") });
  });

  it("refetches and reopens the stream after Retry", async () => {
    mocked.get.mockResolvedValue({ data: job("job-a") });
    const { client } = renderPage();
    await screen.findByRole("button", { name: "Retry (resume)" });
    const firstStreamCount = FakeEventSource.instances.length;
    fireEvent.click(screen.getByRole("button", { name: "Retry (resume)" }));
    await waitFor(() => expect(mocked.post).toHaveBeenCalledWith("/admin/migrations/job-a/retry"));
    await waitFor(() => expect(mocked.get.mock.calls.length).toBeGreaterThanOrEqual(2));
    await waitFor(() => expect(FakeEventSource.instances.length).toBeGreaterThan(firstStreamCount));
    act(() => FakeEventSource.instances.at(-1)?.snapshot(job("job-a", "running")));
    await waitFor(() => expect(client.getQueryData<DetailResponse>(["admin-migrations", "job-a"])?.job.state).toBe("running"));
    expect(await screen.findByText("running")).toBeInTheDocument();
  });

  it("shows a 404 and stops polling", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const notFound = Object.assign(new Error("not found"), { response: { status: 404 } });
    mocked.get.mockRejectedValue(notFound);
    try {
      renderPage();
      expect(await screen.findByText("Migration job not found")).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Back to migrations" })).toBeInTheDocument();
      const callsBeforePollingWindow = mocked.get.mock.calls.length;
      await act(async () => { await vi.advanceTimersByTimeAsync(5_100); });
      expect(mocked.get).toHaveBeenCalledTimes(callsBeforePollingWindow);
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows a load error and retries when asked", async () => {
    mocked.get.mockRejectedValue(new Error("server unavailable"));
    renderPage();
    expect(await screen.findByText("server unavailable")).toBeInTheDocument();
    mocked.get.mockResolvedValue({ data: job("job-a", "running") });
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await screen.findByText("running");
    expect(mocked.get.mock.calls.length).toBeGreaterThanOrEqual(2);
  });
});
