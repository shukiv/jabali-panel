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

const { rows, get, post, request, del, auth } = vi.hoisted(() => ({
  rows: [] as Array<Record<string, unknown>>,
  get: vi.fn(),
  post: vi.fn(),
  request: vi.fn(),
  del: vi.fn(),
  auth: { canManageCustomers: true },
}));
vi.mock("../../../apiClient", () => ({
  apiClient: { get, post, request, delete: del },
  getApiErrorMessage: () => "Request failed",
}));
vi.mock("../../../auth/AuthContext", () => ({ useAuth: () => auth }));
vi.mock("../../../lib/feedback", () => ({
  feedback: {
    message: { success: vi.fn(), error: vi.fn() },
    modal: { confirm: vi.fn() },
  },
}));
vi.mock("../../../hooks/useTableURL", () => ({
  useTableURL: () => ({
    items: rows,
    total: rows.length,
    params: { page: 1, pageSize: 20, q: "", sort: undefined, order: "desc" },
    setParams: vi.fn(),
    isLoading: false,
  }),
}));
import { CustomersPage } from "./CustomersPage";
import { feedback } from "../../../lib/feedback";

const record = (id: string, options: Record<string, unknown> = {}) => ({
  id,
  username: id,
  email: `${id}@example.test`,
  name_first: "Test",
  name_last: "User",
  package_id: "pkg",
  package_name: "Basic",
  suspended: false,
  suspended_by_reseller: false,
  suspended_with_reseller: false,
  created_at: "2026-01-01T00:00:00Z",
  ...options,
});
function mount() {
  return render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <MemoryRouter>
        <CustomersPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function openRowActions(row: HTMLElement) {
  fireEvent.click(within(row).getByRole("button", { name: "More actions" }));
}

async function confirmLatestAction() {
  const confirm = vi.mocked(feedback.modal.confirm);
  const options = confirm.mock.calls.at(-1)?.[0] as { onOk?: () => unknown };
  await options.onOk?.();
}

async function fillCreateForm() {
  fireEvent.click(
    await screen.findByRole("button", { name: "Create customer" }),
  );
  fireEvent.change(screen.getByLabelText("Email"), {
    target: { value: "new@example.test" },
  });
  fireEvent.change(screen.getByLabelText("Username"), {
    target: { value: "new_customer" },
  });
  fireEvent.change(
    document.querySelector(
      'input[autocomplete="new-password"]',
    ) as HTMLInputElement,
    { target: { value: "a-strong-password" } },
  );
  fireEvent.change(screen.getByLabelText("First name"), {
    target: { value: "New" },
  });
  fireEvent.change(screen.getByLabelText("Last name"), {
    target: { value: "Customer" },
  });
  fireEvent.mouseDown(screen.getByRole("combobox", { name: "Package" }));
  fireEvent.click(
    await screen.findByText(/Basic — 100 MB disk, 200 MB bandwidth/),
  );
}

describe("CustomersPage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    rows.splice(
      0,
      rows.length,
      record("active"),
      record("reseller", { suspended: true, suspended_by_reseller: true }),
      record("administrator", { suspended: true }),
      record("parent", { suspended: true, suspended_with_reseller: true }),
    );
    get.mockImplementation(async (path: string) => ({
      data: path.includes("overview")
        ? {
            quota: {
              max_accounts: 10,
              max_disk_mb: 1000,
              max_bandwidth_mb: 1000,
            },
            allocated: { accounts: 4, disk_mb: 200, bandwidth_mb: 300 },
            allowed_packages: [
              {
                id: "pkg",
                name: "Basic",
                disk_quota_mb: 100,
                bandwidth_quota_mb: 200,
              },
            ],
          }
        : {},
    }));
  });
  it("shows one main action and a menu, with state-specific first actions and headers", async () => {
    mount();
    expect(await screen.findByText("Suspended by you")).toBeInTheDocument();
    expect(
      screen.getByText("Suspended by the administrator"),
    ).toBeInTheDocument();
    expect(screen.getByText("Suspended with your account")).toBeInTheDocument();
    expect(screen.getAllByText("Active").length).toBeGreaterThan(0);
    const adminRow = screen.getByRole("row", {
      name: /administrator@example\.test/,
    });
    const activeRow = screen.getByRole("row", { name: /active@example\.test/ });
    const activeActionsCell = within(activeRow).getAllByRole("cell").at(-1)!;
    expect(within(activeActionsCell).getAllByRole("button")).toHaveLength(2);
    expect(within(activeRow).getByRole("button", { name: "Log in as" })).toBeInTheDocument();
    openRowActions(activeRow);
    expect(await screen.findByRole("menuitem", { name: "Edit names" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Change package" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Reset password" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Reset 2FA" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Suspend" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Delete" })).toBeInTheDocument();
    fireEvent.click(within(activeActionsCell).getByRole("button", { name: "More actions" }));

    const resellerRow = screen.getByRole("row", { name: /reseller@example\.test/ });
    const resellerActionsCell = within(resellerRow).getAllByRole("cell").at(-1)!;
    expect(within(resellerActionsCell).getAllByRole("button")[0]).toHaveTextContent("Unsuspend");
    const disabledUnsuspend = within(adminRow).getByRole("button", { name: "Unsuspend" });
    expect(disabledUnsuspend).toBeDisabled();
    openRowActions(adminRow);
    expect(
      screen.getAllByRole("menuitem", { name: "Delete" }).some(
        (item) => item.getAttribute("aria-disabled") === "true",
      ),
    ).toBe(true);
    expect(screen.getByRole("columnheader", { name: "Status" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Created" })).toBeInTheDocument();
    expect(screen.queryByText(/returned an object instead of string/i)).not.toBeInTheDocument();
  });
  it("creates customers with exactly the accepted request fields", async () => {
    post.mockResolvedValue({ data: record("new-customer") });
    mount();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create customer" }),
    );
    fireEvent.change(screen.getByLabelText("Email"), {
      target: { value: "new@example.test" },
    });
    fireEvent.change(screen.getByLabelText("Username"), {
      target: { value: "new_customer" },
    });
    fireEvent.change(
      document.querySelector(
        'input[autocomplete="new-password"]',
      ) as HTMLInputElement,
      { target: { value: "a-strong-password" } },
    );
    fireEvent.change(screen.getByLabelText("First name"), {
      target: { value: "New" },
    });
    fireEvent.change(screen.getByLabelText("Last name"), {
      target: { value: "Customer" },
    });
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "Package" }));
    fireEvent.click(
      await screen.findByText(/Basic — 100 MB disk, 200 MB bandwidth/),
    );
    fireEvent.click(
      screen.getAllByRole("button", { name: "Create customer" }).at(-1)!,
    );
    await waitFor(() => expect(post).toHaveBeenCalled());
    expect(post.mock.calls[0]).toEqual([
      "/reseller/customers",
      {
        email: "new@example.test",
        username: "new_customer",
        password: "a-strong-password",
        name_first: "New",
        name_last: "Customer",
        package_id: "pkg",
      },
    ]);
  });
  it("shows a generated password in the input and sends that value", async () => {
    post.mockResolvedValue({ data: record("new-customer") });
    mount();
    await fillCreateForm();
    const input = document.querySelector(
      'input[autocomplete="new-password"]',
    ) as HTMLInputElement;
    fireEvent.click(screen.getByRole("button", { name: "Generate" }));
    await waitFor(() => expect(input.value).not.toBe("a-strong-password"));
    expect(input.value).toHaveLength(24);
    fireEvent.click(
      screen.getAllByRole("button", { name: "Create customer" }).at(-1)!,
    );
    await waitFor(() => expect(post).toHaveBeenCalled());
    expect(post.mock.calls[0][1]).toMatchObject({ password: input.value });
  });
  it("labels the status row of the detail drawer", async () => {
    get.mockImplementation(async (path: string) => ({
      data: path.includes("overview") ? {} : record("active"),
    }));
    mount();
    fireEvent.click(await screen.findByRole("button", { name: "active" }));
    const drawer = (await screen.findByText("Customer details")).closest(
      ".ant-drawer",
    ) as HTMLElement;
    expect(await within(drawer).findByText("Status")).toBeInTheDocument();
    expect(
      within(drawer).queryByText(/returned an object/i),
    ).not.toBeInTheDocument();
  });
  it.each(["Edit names", "Change package"])(
    "labels the Save button of the %s drawer",
    async (item) => {
      mount();
      openRowActions(
        await screen.findByRole("row", { name: /active@example\.test/ }),
      );
      fireEvent.click(await screen.findByRole("menuitem", { name: item }));
      const drawer = (
        await screen.findByText(item, { selector: ".ant-drawer-title" })
      ).closest(".ant-drawer") as HTMLElement;
      expect(
        within(drawer).getByRole("button", { name: "Save" }),
      ).toBeInTheDocument();
    },
  );
  it("shows the server detail for a reseller quota error", async () => {
    const detail = "The disk allocation would exceed your reseller quota.";
    post.mockRejectedValue({
      response: {
        status: 422,
        data: { error: "reseller_quota_exceeded", detail },
      },
      message: "Request failed",
    });
    mount();
    await fillCreateForm();
    fireEvent.click(
      screen.getAllByRole("button", { name: "Create customer" }).at(-1)!,
    );
    expect(
      await screen.findByText(detail, { exact: true }),
    ).toBeInTheDocument();
  });

  it("shows a message when a suspend action fails", async () => {
    const errorMessage = vi.mocked(feedback.message.error);
    request.mockRejectedValue({
      response: {
        status: 409,
        data: {
          error: "suspended_by_admin",
          detail: "This account was suspended by the server administrator.",
        },
      },
      message: "Request failed",
    });
    mount();
    const row = await screen.findByRole("row", {
      name: /active@example\.test/,
    });
    openRowActions(row);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Suspend" }));
    expect(feedback.modal.confirm).toHaveBeenCalledWith(expect.objectContaining({ title: "Suspend active?" }));
    await confirmLatestAction();
    await waitFor(() => expect(errorMessage).toHaveBeenCalled());
  });

  it("requires delete confirmation before issuing DELETE", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <CustomersPage />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const row = await screen.findByRole("row", {
      name: /active@example\.test/,
    });
    openRowActions(row);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Delete" }));
    expect(request).not.toHaveBeenCalled();
    expect(feedback.modal.confirm).toHaveBeenCalledWith(expect.objectContaining({ title: "Delete active?" }));
    await confirmLatestAction();
    await waitFor(() =>
      expect(del).toHaveBeenCalledWith("/reseller/customers/active"),
    );
  });
  it("keeps the one-time password out of query cache and removes it when closed", async () => {
    post.mockResolvedValue({ data: { password: "one-time-secret" } });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <CustomersPage />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const row = await screen.findByRole("row", {
      name: /active@example\.test/,
    });
    openRowActions(row);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Reset password" }));
    expect(feedback.modal.confirm).toHaveBeenCalledWith(
      expect.objectContaining({ title: "Reset the password for active?" }),
    );
    await confirmLatestAction();
    expect(await screen.findByText("one-time-secret")).toBeInTheDocument();
    expect(post).toHaveBeenCalledWith(
      "/reseller/customers/active/password/reset",
    );
    expect(JSON.stringify(client.getQueryCache().getAll())).not.toContain(
      "one-time-secret",
    );
    expect(
      JSON.stringify(client.getMutationCache().getAll().map((m) => m.state)),
    ).not.toContain("one-time-secret");
    fireEvent.click(
      document.querySelector(".ant-modal-footer button") as HTMLButtonElement,
    );
    await waitFor(() =>
      expect(screen.queryByText("one-time-secret")).not.toBeInTheDocument(),
    );
  });
});
