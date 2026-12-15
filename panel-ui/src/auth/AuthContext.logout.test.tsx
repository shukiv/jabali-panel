import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ get: vi.fn(), delete: vi.fn() }));
vi.mock("../apiClient", () => ({ apiClient: api }));
vi.mock("../kratos", () => ({ logoutBrowser: vi.fn().mockResolvedValue("/logout") }));

import { AuthProvider, useAuth } from "./AuthContext";
import { ACT_AS_KEY } from "../impersonation";

function LogoutButton() {
  const { logout } = useAuth();
  return <button onClick={() => void logout()}>Log out</button>;
}

function renderAuth() {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <AuthProvider><LogoutButton /></AuthProvider>
    </QueryClientProvider>,
  );
}

describe("AuthProvider logout act-as cleanup", () => {
  beforeEach(() => {
    sessionStorage.setItem(ACT_AS_KEY, JSON.stringify({ id: "grant-1", username: "tenant" }));
    api.get.mockResolvedValue({ data: { id: "admin-1", email: "admin@example.test", is_admin: true } });
    api.delete.mockReset().mockResolvedValue(undefined);
  });

  it("removes the act-as grant and stops impersonation before logout", async () => {
    renderAuth();
    fireEvent.click(await screen.findByRole("button", { name: "Log out" }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith("/admin/impersonation/grant-1"));
    expect(sessionStorage.getItem(ACT_AS_KEY)).toBeNull();
  });

  it("still removes the act-as grant when stopping impersonation fails", async () => {
    api.delete.mockRejectedValueOnce(new Error("offline"));
    renderAuth();
    fireEvent.click(await screen.findByRole("button", { name: "Log out" }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith("/admin/impersonation/grant-1"));
    expect(sessionStorage.getItem(ACT_AS_KEY)).toBeNull();
  });
});
