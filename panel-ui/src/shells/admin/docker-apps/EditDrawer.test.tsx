import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App as AntApp } from "antd";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ listCatalog: vi.fn(), patchApp: vi.fn() }));
vi.mock("./api", () => api);
vi.mock("../../../apiClient", () => ({ apiClient: { get: vi.fn().mockResolvedValue({ data: { data: [] } }) } }));
vi.mock("../../../lib/fetchAllPages", () => ({ fetchAllPages: vi.fn().mockResolvedValue([]) }));
vi.mock("./EnvSection", () => ({ EnvSection: () => null }));
vi.mock("../../../hooks/useServerStatus", () => ({ useServerStatus: () => ({ data: undefined }) }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { EditDrawer } from "./EditDrawer";
import type { CatalogEntry, InstalledApp } from "./types";

const entry: CatalogEntry = {
  slug: "ghost", name: "Ghost", version: "6", description: "blog", icon: "icon.svg",
  update_mode: "manual", resources: { cpu: "1", memory: "512m" }, volumes: [], ports: [],
};
const app: InstalledApp = {
  id: "app1", slug: "ghost", name: "Ghost", catalog_version: "6", image_sha: null,
  available_digest: null, last_check_at: null, backup_destination_id: null, status: "running",
  update_mode: "manual", cpu_limit: "1", memory_limit: "512m", pids_limit: 100,
  data_bytes: 0, size_checked_at: null, last_error: null, created_at: "", updated_at: "", ports: [],
};

const renderDrawer = () => render(
  <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <AntApp><EditDrawer open app={app} onClose={() => {}} /></AntApp>
  </QueryClientProvider>,
);

describe("EditDrawer updates", () => {
  beforeEach(() => {
    api.listCatalog.mockReset().mockResolvedValue([entry]);
    api.patchApp.mockReset().mockResolvedValue(undefined);
  });

  it("updates limits on a running app without submitting domain or ports", async () => {
    renderDrawer();
    await screen.findByText("Save");
    const cpu = await screen.findByPlaceholderText("0.5");
    fireEvent.change(cpu, { target: { value: "2" } });
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => expect(api.patchApp).toHaveBeenCalledTimes(1));
    expect(api.patchApp.mock.calls[0][1]).toMatchObject({ cpu_limit: "2", update_mode: "manual" });
    expect(api.patchApp.mock.calls[0][1]).not.toHaveProperty("domain");
    expect(api.patchApp.mock.calls[0][1]).not.toHaveProperty("ports");
  });

  it("keeps Save disabled until the catalog has seeded the drawer", () => {
    api.listCatalog.mockReturnValue(new Promise(() => {}));
    renderDrawer();
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
  });

  it("sends an empty CPU limit when the admin clears the limit", async () => {
    const { baseElement } = renderDrawer();
    await screen.findByPlaceholderText("0.5");
    const drawers = baseElement.querySelectorAll(".ant-drawer");
    const drawer = drawers[drawers.length - 1];
    const cpu = drawer?.querySelector<HTMLInputElement>('input[placeholder="0.5"]');
    if (!drawer || !cpu) throw new Error("Expected the edit drawer CPU field");
    const save = drawer.querySelector<HTMLButtonElement>("button.ant-btn-primary");
    if (!save) throw new Error("Expected the edit drawer Save button");
    await waitFor(() => expect(save).toBeEnabled());
    fireEvent.change(cpu, { target: { value: "2" } });
    fireEvent.change(cpu, { target: { value: "" } });
    expect(cpu).toHaveValue("");
    fireEvent.click(save);
    await waitFor(() => expect(api.patchApp).toHaveBeenCalledTimes(1));
    expect(api.patchApp.mock.calls[0][1]).toMatchObject({ cpu_limit: "" });
  });
});
