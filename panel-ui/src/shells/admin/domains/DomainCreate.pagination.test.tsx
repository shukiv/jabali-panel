import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ get: vi.fn() }));
vi.mock("../../../apiClient", () => ({ apiClient: { get: api.get } }));
vi.mock("../../../hooks/useQueries", () => ({ useCreateMutation: () => ({ mutateAsync: vi.fn(), isPending: false }) }));
vi.mock("../../../hooks/useServerCapabilities", () => ({ useServerCapabilities: () => ({ data: { mail_enabled: false } }) }));
vi.mock("react-router", () => ({ useNavigate: () => vi.fn() }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));

import { DomainCreate } from "./DomainCreate";

it("offers user 201 from the second page", async () => {
  api.get.mockImplementation(async (url: string) => {
    if (url.startsWith("/users?") && url.includes("page=1")) {
      return {
        data: {
          data: Array.from({ length: 200 }, (_, i) => ({ id: `u${i + 1}`, email: `user${i + 1}@example.test`, username: `user${i + 1}` })),
          total: 201,
        },
      };
    }
    if (url.startsWith("/users?") && url.includes("page=2")) {
      return { data: { data: [{ id: "u201", email: "user201@example.test", username: "user201" }], total: 201 } };
    }
    if (url.startsWith("/users?") && url.includes("page_size=500")) {
      return {
        data: {
          data: Array.from({ length: 200 }, (_, i) => ({ id: `u${i + 1}`, email: `user${i + 1}@example.test`, username: `user${i + 1}` })),
          total: 201,
        },
      };
    }
    return { data: { templates: [] } };
  });
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><DomainCreate /></QueryClientProvider>);
  await waitFor(() => expect(api.get).toHaveBeenCalledWith(expect.stringContaining("page=2")));
  fireEvent.mouseDown(screen.getByLabelText("domaincreate.user"));
  const search = screen.getByRole("combobox", { name: "domaincreate.user" });
  fireEvent.change(search, { target: { value: "user201" } });
  expect(await screen.findByText("user201@example.test (user201)")).toBeInTheDocument();
});
