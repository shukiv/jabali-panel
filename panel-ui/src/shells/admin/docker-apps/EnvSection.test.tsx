import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App as AntApp } from "antd";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ getEnv: vi.fn(), putEnv: vi.fn() }));
vi.mock("./api", () => ({ ...api, regenerateEnv: vi.fn() }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { EnvSection } from "./EnvSection";

it("invalidates the installed Docker apps after saving environment values", async () => {
  api.getEnv.mockResolvedValue([{ name: "MODE", value: "old", secret: false, generated: false }]);
  api.putEnv.mockResolvedValue(undefined);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = vi.spyOn(qc, "invalidateQueries");
  render(<QueryClientProvider client={qc}><AntApp><EnvSection appId="app-1" active /></AntApp></QueryClientProvider>);
  const input = await screen.findByDisplayValue("old");
  fireEvent.change(input, { target: { value: "new" } });
  fireEvent.click(screen.getByRole("button", { name: /Save environment/ }));
  fireEvent.click(await screen.findByRole("button", { name: "envsection.save_recreate" }));
  await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ["docker-apps-installed"] }));
});
