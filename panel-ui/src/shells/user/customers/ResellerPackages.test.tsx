import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

const { get, post, patch, request, del, auth, state } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  patch: vi.fn(),
  request: vi.fn(),
  del: vi.fn(),
  auth: { canManageCustomers: true },
  state: { own: [] as Array<Record<string, unknown>> },
}));
vi.mock("../../../apiClient", () => ({
  apiClient: { get, post, patch, request, delete: del },
  getApiErrorMessage: () => "Request failed",
}));
vi.mock("../../../auth/AuthContext", () => ({ useAuth: () => auth }));
vi.mock("../../../lib/feedback", () => ({
  feedback: {
    message: { success: vi.fn(), error: vi.fn() },
    modal: { confirm: vi.fn() },
  },
}));
const customer = {
  id: "active",
  username: "active",
  email: "active@example.test",
  name_first: "Test",
  name_last: "User",
  package_id: "own1",
  package_name: "Mine 1",
  suspended: false,
  suspended_by_reseller: false,
  suspended_with_reseller: false,
  created_at: "2026-01-01T00:00:00Z",
};
vi.mock("../../../hooks/useTableURL", () => ({
  useTableURL: () => ({
    items: [customer],
    total: 1,
    params: { page: 1, pageSize: 20, q: "", sort: undefined, order: "desc" },
    setParams: vi.fn(),
    isLoading: false,
  }),
}));
import { CustomersPage } from "./CustomersPage";
import { feedback } from "../../../lib/feedback";

const base = {
  id: "base1",
  name: "Starter",
  disk_quota_mb: 1000,
  bandwidth_quota_mb: 2000,
  max_domains: 5,
  max_email_accounts: 10,
  max_databases: 0,
  max_database_users: 3,
  max_ftp_accounts: 2,
  max_background_workers: 7,
  ssh_enabled: false,
  git_deploy_enabled: true,
  composer_enabled: true,
};
const own = (n: number, options: Record<string, unknown> = {}) => ({
  ...base,
  id: `own${n}`,
  name: `Mine ${n}`,
  base_package_id: "base1",
  base_package_name: "Starter",
  disk_quota_mb: 500,
  bandwidth_quota_mb: 700,
  customers: 0,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
  ...options,
});

function mount(entry = "/customers?tab=packages") {
  return render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <MemoryRouter initialEntries={[entry]}>
        <CustomersPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const rejection = (status: number, data: Record<string, unknown>) => ({
  response: { status, data },
  message: "Request failed",
});

async function openEdit() {
  const row = (await screen.findByText("Mine 1")).closest("tr") as HTMLElement;
  fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
  return screen.findByLabelText("Name");
}

async function renameAndSave(name = "Renamed") {
  fireEvent.change(await openEdit(), { target: { value: name } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
}

const formItem = (label: string) =>
  screen.getByLabelText(label).closest(".ant-form-item") as HTMLElement;

describe("reseller packages", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    state.own = [own(1), own(2, { customers: 2 })];
    get.mockImplementation(async (path: string) => {
      if (path.includes("overview"))
        return {
          data: {
            quota: { max_accounts: 10, max_disk_mb: 5000, max_bandwidth_mb: 5000 },
            allocated: { accounts: 1, disk_mb: 500, bandwidth_mb: 700 },
            allowed_packages: [base],
          },
        };
      if (path.includes("reseller/packages"))
        return {
          data: { data: state.own, total: state.own.length, page: 1, page_size: 20 },
        };
      if (path.includes("reseller/customers/")) return { data: customer };
      return { data: {} };
    });
  });

  it("opens the Packages tab from ?tab=packages and lists the packages", async () => {
    mount();
    const row = (await screen.findByText("Mine 1")).closest("tr") as HTMLElement;
    expect(within(row).getByText("Starter")).toBeInTheDocument();
    expect(within(row).getByText("500 MB")).toBeInTheDocument();
    expect(within(row).getByText("700 MB")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "New package" })).toBeEnabled();
    expect(
      screen.queryByRole("row", { name: /active@example\.test/ }),
    ).not.toBeInTheDocument();
  });

  it("keeps Customers as the default tab", async () => {
    mount("/customers");
    expect(
      await screen.findByRole("row", { name: /active@example\.test/ }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "New package" }),
    ).not.toBeInTheDocument();
  });

  it("disables New package at 20 packages", async () => {
    state.own = Array.from({ length: 20 }, (_, index) => own(index + 1));
    mount();
    await screen.findByText("Mine 20");
    expect(screen.getByRole("button", { name: "New package" })).toBeDisabled();
  });

  it("disables Delete while customers are on the package", async () => {
    mount();
    const row = (await screen.findByText("Mine 2")).closest("tr") as HTMLElement;
    fireEvent.click(within(row).getByRole("button", { name: "More actions" }));
    expect(
      await screen.findByRole("menuitem", { name: "Delete" }),
    ).toHaveAttribute("aria-disabled", "true");
  });

  it("deletes an unused package only after the confirm", async () => {
    del.mockResolvedValue({});
    mount();
    const row = (await screen.findByText("Mine 1")).closest("tr") as HTMLElement;
    fireEvent.click(within(row).getByRole("button", { name: "More actions" }));
    const item = await screen.findByRole("menuitem", { name: "Delete" });
    expect(item).not.toHaveAttribute("aria-disabled", "true");
    fireEvent.click(item);
    expect(del).not.toHaveBeenCalled();
    const confirm = vi.mocked(feedback.modal.confirm);
    expect(confirm).toHaveBeenCalledWith(
      expect.objectContaining({ title: "Delete Mine 1?" }),
    );
    const options = confirm.mock.calls.at(-1)?.[0] as { onOk?: () => unknown };
    await options.onOk?.();
    await waitFor(() =>
      expect(del).toHaveBeenCalledWith("/reseller/packages/own1"),
    );
  });

  it("says how many customers block a refused delete", async () => {
    del.mockRejectedValue(rejection(409, { error: "package_in_use", users: 3 }));
    mount();
    const row = (await screen.findByText("Mine 1")).closest("tr") as HTMLElement;
    fireEvent.click(within(row).getByRole("button", { name: "More actions" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Delete" }));
    const confirm = vi.mocked(feedback.modal.confirm);
    const options = confirm.mock.calls.at(-1)?.[0] as { onOk?: () => unknown };
    await options.onOk?.();
    await waitFor(() =>
      expect(feedback.message.error).toHaveBeenCalledWith(
        "3 customers are on this package. Move them to another package first.",
      ),
    );
  });

  it("fills the form from the picked base and applies its ceilings", async () => {
    mount();
    fireEvent.click(await screen.findByRole("button", { name: "New package" }));
    fireEvent.mouseDown(
      await screen.findByRole("combobox", { name: "Base package" }),
    );
    fireEvent.click(
      await waitFor(() => {
        const option = document.querySelector(
          '.ant-select-item-option[title="Starter"]',
        );
        if (!option) throw new Error("base option was not rendered");
        return option;
      }),
    );
    const disk = await screen.findByLabelText("Disk (MB)");
    expect(disk).toHaveValue("1000");
    expect(disk).toHaveAttribute("aria-valuemax", "1000");
    expect(disk).toHaveAttribute("aria-valuemin", "1");
    expect(screen.getByLabelText("Bandwidth (MB)")).toHaveValue("2000");
    expect(screen.getByLabelText("Domains")).toHaveAttribute("aria-valuemax", "5");
    // An unlimited base: any value, 0 included.
    const databases = screen.getByLabelText("Databases");
    expect(databases).toHaveValue("0");
    expect(databases).not.toHaveAttribute("aria-valuemax");
    expect(databases).toHaveAttribute("aria-valuemin", "0");
    expect(screen.getByLabelText("FTP accounts")).toHaveAttribute("aria-valuemax", "2");
    const workers = screen.getByLabelText("Background workers");
    expect(workers).toHaveValue("7");
    expect(workers).toHaveAttribute("aria-valuemax", "7");
    expect(workers).toHaveAttribute("aria-valuemin", "0");
    expect(within(formItem("Disk (MB)")).getByText("Base: 1000 MB")).toBeInTheDocument();
    expect(within(formItem("Databases")).getByText("0 = unlimited")).toBeInTheDocument();
    const ssh = screen.getByRole("switch", { name: "SSH access" });
    expect(ssh).toBeDisabled();
    expect(ssh).toHaveAttribute("aria-checked", "false");
    const git = screen.getByRole("switch", { name: "Git deploy" });
    expect(git).toBeEnabled();
    expect(git).toHaveAttribute("aria-checked", "true");
  });

  it("creates with the base and every field", async () => {
    post.mockResolvedValue({ data: own(3) });
    mount();
    fireEvent.click(await screen.findByRole("button", { name: "New package" }));
    fireEvent.mouseDown(
      await screen.findByRole("combobox", { name: "Base package" }),
    );
    fireEvent.click(
      await waitFor(() => {
        const option = document.querySelector(
          '.ant-select-item-option[title="Starter"]',
        );
        if (!option) throw new Error("base option was not rendered");
        return option;
      }),
    );
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Small" } });
    await screen.findByLabelText("Disk (MB)");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(post).toHaveBeenCalled());
    const { id: baseID, name: _baseName, ...fields } = base;
    expect(post.mock.calls[0]).toEqual([
      "/reseller/packages",
      { base_package_id: baseID, name: "Small", ...fields },
    ]);
  });

  it("clamps background workers to the base before submit", async () => {
    post.mockResolvedValue({ data: own(3) });
    mount();
    fireEvent.click(await screen.findByRole("button", { name: "New package" }));
    fireEvent.mouseDown(
      await screen.findByRole("combobox", { name: "Base package" }),
    );
    fireEvent.click(
      await waitFor(() => {
        const option = document.querySelector(
          '.ant-select-item-option[title="Starter"]',
        );
        if (!option) throw new Error("base option was not rendered");
        return option;
      }),
    );
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Small" } });
    const workers = await screen.findByLabelText("Background workers");
    fireEvent.change(workers, { target: { value: "99" } });
    fireEvent.blur(workers);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(post).toHaveBeenCalled());
    expect(post.mock.calls[0][1].max_background_workers).toBeLessThanOrEqual(7);
  });

  it("puts a field error from the server on that field", async () => {
    patch.mockRejectedValue(
      rejection(422, { error: "above_base", field: "disk_quota_mb" }),
    );
    mount();
    await renameAndSave();
    const message = await screen.findByText(
      "This can't be higher than the base package.",
    );
    expect(formItem("Disk (MB)")).toContainElement(message);
  });

  it("puts name_taken on the name field", async () => {
    patch.mockRejectedValue(rejection(409, { error: "name_taken" }));
    mount();
    await renameAndSave();
    const message = await screen.findByText(
      "You already have a package with that name.",
    );
    expect(formItem("Name")).toContainElement(message);
  });

  it("explains a quota_disk refusal as the reseller's allowance", async () => {
    patch.mockRejectedValue(rejection(422, { error: "quota_disk" }));
    mount();
    await renameAndSave();
    expect(
      await screen.findByText(
        "The customers on this package would go over your disk allowance.",
      ),
    ).toBeInTheDocument();
  });

  it("edits with PATCH of only the changed fields and never the base", async () => {
    patch.mockResolvedValue({ data: own(1, { name: "Renamed" }) });
    mount();
    await renameAndSave();
    await waitFor(() => expect(patch).toHaveBeenCalled());
    expect(patch.mock.calls[0]).toEqual([
      "/reseller/packages/own1",
      { name: "Renamed" },
    ]);
    expect(post).not.toHaveBeenCalled();
  });

  const groupLabels = () =>
    Array.from(document.querySelectorAll(".ant-select-item-group")).map(
      (node) => node.textContent,
    );

  it("lists allowed and own packages as two groups when creating a customer", async () => {
    mount("/customers");
    fireEvent.click(await screen.findByRole("button", { name: "Create customer" }));
    await screen.findByText("Mine 1");
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "Package" }));
    await waitFor(() =>
      expect(groupLabels()).toEqual(["Allowed packages", "My packages"]),
    );
    expect(
      screen.getByText("Starter — 1000 MB disk, 2000 MB bandwidth"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Mine 1 — 500 MB disk, 700 MB bandwidth"),
    ).toBeInTheDocument();
  });

  it("lists both groups when changing a customer's package", async () => {
    mount("/customers");
    const row = await screen.findByRole("row", { name: /active@example\.test/ });
    fireEvent.click(within(row).getByRole("button", { name: "More actions" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Change package" }));
    fireEvent.mouseDown(await screen.findByRole("combobox", { name: "Package" }));
    await waitFor(() =>
      expect(groupLabels()).toEqual(["Allowed packages", "My packages"]),
    );
  });

  it("shows the limits of an own package in the customer details", async () => {
    mount("/customers");
    const row = await screen.findByRole("row", { name: /active@example\.test/ });
    await waitFor(() => expect(get).toHaveBeenCalledWith("/reseller/packages"));
    fireEvent.click(within(row).getByRole("button", { name: "active" }));
    expect(await screen.findByText(/\/ 700 MB/)).toBeInTheDocument();
  });
});
