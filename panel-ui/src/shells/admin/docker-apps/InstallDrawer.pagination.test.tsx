import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App as AntApp } from "antd";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ get: vi.fn() }));
vi.mock("../../../apiClient", () => ({ apiClient: { get: api.get } }));
vi.mock("./api", () => ({ installApp: vi.fn().mockResolvedValue({}) }));
vi.mock("../../../hooks/useServerStatus", () => ({ useServerStatus: () => ({ data: undefined }) }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { InstallDrawer } from "./InstallDrawer";
import type { CatalogEntry } from "./types";

const entry: CatalogEntry = {
  slug: "ghost", name: "Ghost", version: "6", description: "blog", icon: "icon.svg",
  update_mode: "manual", resources: { cpu: "1", memory: "512m" }, volumes: [], ports: [], requires_domain: true,
};

describe("InstallDrawer domain pagination", () => {
  it("offers a domain returned on page 2", async () => {
    api.get.mockImplementation(async (url: string) => {
      if (url.startsWith("/domains?") && url.includes("page=1")) return { data: { data: Array.from({ length: 200 }, (_, i) => ({ id: `d${i + 1}`, name: `domain-${i + 1}.example` })), total: 201 } };
      if (url.startsWith("/domains?") && url.includes("page=2")) return { data: { data: [{ id: "d201", name: "page-two.example" }], total: 201 } };
      if (url.startsWith("/domains?") && url.includes("pageSize=500")) return { data: { data: Array.from({ length: 200 }, (_, i) => ({ id: `d${i + 1}`, name: `domain-${i + 1}.example` })), total: 201 } };
      return { data: { data: [] } };
    });
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <AntApp><InstallDrawer open entry={entry} onClose={() => {}} /></AntApp>
      </QueryClientProvider>,
    );
    const search = screen.getAllByRole("combobox")[0];
    if (!search) throw new Error("Expected the domain picker search input");
    fireEvent.mouseDown(search);
    fireEvent.change(search, { target: { value: "page-two" } });
    expect(await screen.findAllByText("page-two.example")).not.toHaveLength(0);
    expect(api.get).toHaveBeenCalledWith(expect.stringContaining("page=2"));
  });
});
