import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }));

vi.mock("../../../apiClient", () => ({ apiClient: api }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));

import { FleetCacheDoctor } from "./FleetCacheDoctor";

function renderDoctor() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <App>
      <QueryClientProvider client={client}>
        <FleetCacheDoctor />
      </QueryClientProvider>
    </App>,
  );
}

beforeEach(() => {
  api.get.mockImplementation((url: string) => {
    if (url === "/admin/cache/doctor-runs") return Promise.resolve({ data: { runs: [] } });
    if (url === "/admin/cache/doctor-runs/run-1") {
      return Promise.resolve({
        data: {
          run: {
            id: "run-1",
            kind: "doctor",
            state: "done",
            triggered_by: "admin",
            total: 1,
            checked: 1,
            drifted: 1,
            repaired: 0,
            refreshed: 0,
            failed: 0,
            first_error: "",
            results: [{
              install_id: "install-1",
              path: "/site",
              healthy: false,
              drifted: true,
              stale_options: 2,
              stale_option_names: ["active_plugins", "home"],
              stale_repaired: false,
            }],
          },
        },
      });
    }
    return Promise.resolve({ data: {} });
  });
  api.post.mockResolvedValue({ data: { id: "run-1" } });
});

describe("FleetCacheDoctor stale options", () => {
  it("shows the stale option count and names in the run result", async () => {
    renderDoctor();
    fireEvent.click(await screen.findByRole("button", { name: "Run doctor" }));

    expect(await screen.findByText(/stale cached options: 2 \(active_plugins, home\)/)).toBeTruthy();
  });
});
