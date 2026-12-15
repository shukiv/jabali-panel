import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, cleanup } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router";

vi.mock("../../../apiClient", () => ({ apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));
vi.mock("../../../lib/feedback", () => ({ feedback: { message: { error: vi.fn() } } }));
import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";
import type { AdminReseller } from "../../../hooks/useAdminReseller";
import { AdminResellerCard } from "./AdminResellerCard";

const mocked = apiClient as unknown as { get: ReturnType<typeof vi.fn>; post: ReturnType<typeof vi.fn>; put: ReturnType<typeof vi.fn>; delete: ReturnType<typeof vi.fn> };
const plain = { is_reseller: false, parent: null, quota: { max_accounts: 0, max_disk_mb: 0, max_bandwidth_mb: 0 }, allocated: { accounts: 0, disk_mb: 0, bandwidth_mb: 0 }, allowed_packages: [], customers: [] };
const reseller = { ...plain, is_reseller: true, quota: { max_accounts: 5, max_disk_mb: 100, max_bandwidth_mb: 200 }, allocated: { accounts: 3, disk_mb: 20, bandwidth_mb: 50 }, allowed_packages: [], customers: [] };

afterEach(() => { cleanup(); mocked.get.mockReset(); mocked.post.mockReset(); mocked.put.mockReset(); mocked.delete.mockReset(); });

function renderCard(state: AdminReseller) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mocked.get.mockImplementation((url: string) => Promise.resolve({ data: url === "/packages" ? { data: [] } : url === "/users" ? { data: [
    { id: "01J5USER0000000000000000002", username: "customer", is_admin: false, is_reseller: false, parent_username: null },
    { id: "01J5USER0000000000000000003", username: "customer2", is_admin: false, is_reseller: false, parent_username: null },
  ], total: 2 } : state }));
  return render(<MemoryRouter><QueryClientProvider client={qc}><App><AdminResellerCard userId="01J5USER0000000000000000001" /></App></QueryClientProvider></MemoryRouter>);
}

describe("AdminResellerCard", () => {
  it("renders the plain account state and posts when making a reseller", async () => {
    renderCard(plain);
    const make = await screen.findByRole("button", { name: "Make reseller" });
    fireEvent.click(make);
    fireEvent.click(await screen.findByRole("button", { name: "OK" }));
    await waitFor(() => expect(mocked.post).toHaveBeenCalledWith("/admin/users/01J5USER0000000000000000001/reseller"));
  });

  it("renders reseller allocations and saves totals with PUT", async () => {
    renderCard(reseller);
    expect(await screen.findByText("3 of 5 used")).toBeInTheDocument();
    mocked.put.mockResolvedValue({ data: reseller });
    fireEvent.click(screen.getAllByRole("button", { name: "Save" })[0]);
    await waitFor(() => expect(mocked.put).toHaveBeenCalledWith("/admin/users/01J5USER0000000000000000001/reseller/quota", { max_accounts: 5, max_disk_mb: 100, max_bandwidth_mb: 200 }));
  });

  it("attaches selected accounts individually and reports the outcome", async () => {
    renderCard(reseller);
    fireEvent.click(await screen.findByRole("button", { name: "Attach accounts" }));
    const select = (await screen.findAllByRole("combobox")).at(-1);
    if (!select) throw new Error("account select was not rendered");
    fireEvent.mouseDown(select);
    fireEvent.click(await screen.findByText("customer"));
    fireEvent.click(await screen.findByText("customer2"));
    mocked.post.mockImplementation((_url: string, body: { user_id: string }) => body.user_id.endsWith("2")
      ? Promise.reject({ response: { status: 409, data: { error: "reseller_has_customers", detail: "quota reached" } } })
      : Promise.resolve({ data: reseller }));
    fireEvent.click(screen.getByRole("button", { name: "Attach selected accounts" }));
    await waitFor(() => expect(mocked.post).toHaveBeenCalledWith("/admin/users/01J5USER0000000000000000001/reseller/customers", { user_id: "01J5USER0000000000000000002" }));
    expect(await screen.findByText("customer: quota reached")).toBeInTheDocument();
    expect(mocked.post).toHaveBeenCalledWith("/admin/users/01J5USER0000000000000000001/reseller/customers", { user_id: "01J5USER0000000000000000003" });
    expect(await screen.findByText("customer2: Attached")).toBeInTheDocument();
  });

  it("shows a feedback error when detaching a customer fails", async () => {
    const customerState = { ...plain, parent: { id: "01J5USER0000000000000000009", username: "reseller" } };
    mocked.delete.mockRejectedValue({ response: { status: 409, data: { error: "not_found", detail: "x" } } });
    renderCard(customerState);

    fireEvent.click(await screen.findByRole("button", { name: "Detach" }));
    fireEvent.click(await screen.findByRole("button", { name: "OK" }));

    await waitFor(() => expect(mocked.delete).toHaveBeenCalledWith("/admin/users/01J5USER0000000000000000009/reseller/customers/01J5USER0000000000000000001"));
    await waitFor(() => expect(feedback.message.error).toHaveBeenCalledWith("x"));
  });
});
