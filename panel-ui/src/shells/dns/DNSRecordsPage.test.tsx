import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ get: vi.fn(), delete: vi.fn() }));
vi.mock("../../apiClient", () => ({ apiClient: api }));
vi.mock("../../components/RowActions", () => ({
  RowActions: ({ actions }: { actions: { label: string; onClick?: () => void }[] }) => (
    <>{actions.map((action, i) => <button key={`${action.label}-${i}`} onClick={action.onClick}>{action.label}</button>)}</>
  ),
}));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { DNSRecordsPanel } from "./DNSRecordsPage";

it("keeps both records deleted when delete requests overlap", async () => {
  api.get.mockImplementation(async (url: string) => {
    if (url === "/domains/d1") return { data: { id: "d1", name: "example.test" } };
    if (url.endsWith("/dns/zone")) return { data: { zone: { id: "z1", domain_id: "d1", is_enabled: true, serial: 1, refresh_seconds: 3600, retry_seconds: 600, expire_seconds: 86400, minimum_ttl: 300 } } };
    if (url.endsWith("/dns/records")) return { data: { records: [
      { id: "r1", zone_id: "z1", name: "one", type: "A", content: "192.0.2.1", ttl: 300, managed: false, is_enabled: true },
      { id: "r2", zone_id: "z1", name: "two", type: "A", content: "192.0.2.2", ttl: 300, managed: false, is_enabled: true },
    ] } };
    return { data: { system_records: [], policy: {}, is_admin: true } };
  });
  const pending = new Map<string, () => void>();
  api.delete.mockImplementation((url: string) => new Promise<void>((resolve) => pending.set(url, resolve)));
  render(<MemoryRouter initialEntries={["/jabali-admin/dns/d1"]}><DNSRecordsPanel domainId="d1" /></MemoryRouter>);
  await screen.findByText("one");
  fireEvent.click(screen.getAllByRole("button", { name: "Delete" })[0]);
  fireEvent.click(screen.getAllByRole("button", { name: "Delete" })[1]);
  await waitFor(() => expect(api.delete).toHaveBeenCalledTimes(2));
  pending.get("/dns/records/r1")?.();
  pending.get("/dns/records/r2")?.();
  await waitFor(() => {
    expect(screen.queryByText("one")).not.toBeInTheDocument();
    expect(screen.queryByText("two")).not.toBeInTheDocument();
  });
});
