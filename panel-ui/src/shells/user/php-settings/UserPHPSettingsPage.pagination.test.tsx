import { fireEvent, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ get: vi.fn() }));
vi.mock("../../../apiClient", () => ({ apiClient: { get: api.get } }));
vi.mock("../../../identity", () => ({ getIdentity: vi.fn().mockResolvedValue(null) }));
vi.mock("../../../hooks/useTabParam", () => ({ useTabParam: () => ["settings", vi.fn()] }));
vi.mock("../../../components/domains/DomainPHPSettingsPanel", () => ({ DomainPHPSettingsPanel: () => null }));
vi.mock("./UserPHPPerformanceCard", () => ({ UserPHPPerformanceCard: () => null }));
vi.mock("./UserPHPOpcacheCard", () => ({ UserPHPOpcacheCard: () => null }));
vi.mock("./DomainEnvVarsCard", () => ({ DomainEnvVarsCard: () => null }));
vi.mock("./PHPExtensionsCard", () => ({ PHPExtensionsCard: () => null }));
vi.mock("./PHPXdebugCard", () => ({ PHPXdebugCard: () => null }));
vi.mock("../../../components/CollapsibleAlert", () => ({ CollapsibleAlert: () => null }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { UserPHPSettingsPage } from "./UserPHPSettingsPage";

it("offers a tenant domain returned on page 2", async () => {
  api.get.mockImplementation(async (url: string) => {
    if (url.startsWith("/domains?") && url.includes("page=1")) return { data: { data: [], total: 201 } };
    if (url.startsWith("/domains?") && url.includes("page=2")) return { data: { data: [{ id: "d201", name: "page-two.example", user_id: "u1" }], total: 201 } };
    if (url === "/domains") return { data: { data: Array.from({ length: 200 }, (_, i) => ({ id: `d${i + 1}`, name: `domain-${i + 1}.example`, user_id: "u1" })), total: 201 } };
    if (url === "/php/versions") return { data: { versions: [] } };
    return { data: { version: "", channel: "latest" } };
  });
  render(<UserPHPSettingsPage />);
  fireEvent.mouseDown(await screen.findByText("userphpsettingspage.select_a_domain"));
  expect(await screen.findAllByText("page-two.example")).not.toHaveLength(0);
  expect(api.get).toHaveBeenCalledWith(expect.stringContaining("page=2"));
});
