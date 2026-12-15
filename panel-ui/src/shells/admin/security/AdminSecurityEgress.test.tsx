import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App as AntApp } from "antd";
import { fireEvent, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({ update: vi.fn(), users: [
  { id: "user-a", username: "Alice", email: "alice@example.test", is_admin: false },
  { id: "user-b", username: "Bob", email: "bob@example.test", is_admin: false },
] }));
vi.mock("../../../apiClient", () => ({ apiClient: { get: vi.fn().mockResolvedValue({ data: { buckets: [] } }), put: vi.fn(), post: vi.fn() } }));
vi.mock("../../../hooks/useQueries", () => ({ useListQuery: () => ({ items: state.users, isLoading: false }) }));
vi.mock("../../../hooks/useUserEgress", () => ({
  useEgressSummary: () => ({ data: { state_counts: {}, total_drops: 0 } }),
  usePendingEgressRequests: () => ({ data: { data: [], total: 0 } }),
  useUserEgressPolicy: (id?: string) => id === "user-b"
    ? { isLoading: false, isError: true, data: undefined }
    : { isLoading: false, isError: false, data: { user_id: "user-a", state: "enforced", allowed_extra: [{ cidr: "198.51.100.0/24", port: 443, protocol: "tcp", comment: "Alice only" }] } },
  useUpdateUserEgress: () => ({ mutateAsync: state.update, isPending: false }),
  useDecideEgressRequest: () => ({ mutate: vi.fn() }),
}));
vi.mock("./EgressMaturePromotion", () => ({ EgressMaturePromotion: () => null }));
vi.mock("../../../components/Sparkline", () => ({ Sparkline: () => null }));
vi.mock("../../../components/Timestamp", () => ({ Timestamp: () => null }));
vi.mock("../../../components/CollapsibleAlert", () => ({ CollapsibleAlert: () => null }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (k: string) =>
      k === "adminsecurityegress.failed_to_load_egress_policy"
        ? "Failed to load egress policy"
        : k,
  }),
}));

import { AdminSecurityEgress } from "./AdminSecurityEgress";

it("does not show or submit user A's policy when user B's policy request fails", async () => {
  state.update.mockReset();
  render(<QueryClientProvider client={new QueryClient()}><AntApp><AdminSecurityEgress /></AntApp></QueryClientProvider>);
  const editButtons = await screen.findAllByRole("button", { name: "Edit policy" });
  fireEvent.click(editButtons[0]);
  await screen.findByDisplayValue("198.51.100.0/24");
  fireEvent.click(screen.getAllByRole("button", { name: "Edit policy" })[1]);
  await screen.findByText("Failed to load egress policy");
  expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
  expect(screen.queryByDisplayValue("198.51.100.0/24")).not.toBeInTheDocument();
  expect(state.update).not.toHaveBeenCalled();
});
