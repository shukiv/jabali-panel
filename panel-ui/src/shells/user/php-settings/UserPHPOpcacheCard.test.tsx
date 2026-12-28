// GH #2964: the administrator's OPcache value is the tenant's ceiling. The form
// shows it, limits a size to it, makes the other administrator-set fields
// read-only, and a save never sends a field the administrator owns.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { UserPHPOpcacheCard } from "./UserPHPOpcacheCard";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));
vi.mock("../../../lib/feedback", () => ({
  feedback: { message: { success: vi.fn(), error: vi.fn() } },
}));

import { apiClient } from "../../../apiClient";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  put: ReturnType<typeof vi.fn>;
};

type Vals = {
  enable: boolean | null;
  validate_timestamps: boolean | null;
  memory_consumption_mb: number | null;
  max_accelerated_files: number | null;
  revalidate_freq: number | null;
  jit_enabled: boolean | null;
  jit_buffer_size_mb: number | null;
};

const none: Vals = {
  enable: null,
  validate_timestamps: null,
  memory_consumption_mb: null,
  max_accelerated_files: null,
  revalidate_freq: null,
  jit_enabled: null,
  jit_buffer_size_mb: null,
};

function mockApi(admin: Partial<Vals>, tenant: Partial<Vals> = {}) {
  const a = { ...none, ...admin };
  const t = { ...none, ...tenant };
  mocked.put.mockReset().mockResolvedValue({ data: {} });
  mocked.get.mockReset().mockImplementation(async (url: string) => {
    if (url.startsWith("/me/php-pool-tuning")) {
      return { data: { pools: [{ php_version: "8.4", is_default: true }] } };
    }
    // The effective value: the administrator's where set, else the tenant's.
    const eff = Object.fromEntries(
      Object.keys(none).map((k) => [k, (a as Record<string, unknown>)[k] ?? (t as Record<string, unknown>)[k] ?? null]),
    );
    return { data: { php_version: "8.4", ...eff, file_cache: null, admin: a, tenant: t } };
  });
}

function renderCard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <App>
        <UserPHPOpcacheCard />
      </App>
    </QueryClientProvider>,
  );
}

const field = (label: string) => screen.getByText(label).closest("div") as HTMLElement;

describe("UserPHPOpcacheCard — administrator ceiling (GH #2964)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("shows the administrator's value under the field", async () => {
    mockApi({ memory_consumption_mb: 999, max_accelerated_files: 100000 });
    renderCard();
    expect(await screen.findByText("Your administrator allows up to 999 MB")).toBeTruthy();
    expect(screen.getByText("Your administrator allows up to 100000")).toBeTruthy();
  });

  it("limits a size to the administrator's value", async () => {
    mockApi({ memory_consumption_mb: 192 });
    renderCard();
    await screen.findByText("Your administrator allows up to 192 MB");
    fireEvent.mouseDown(within(field("Memory")).getByRole("combobox"));
    await waitFor(() => expect(screen.getAllByText("192 MB").length).toBeGreaterThan(0));
    expect(screen.queryByText("256 MB")).toBeNull();
    expect(screen.queryByText("512 MB")).toBeNull();
  });

  it("makes a non-size field the administrator set read-only", async () => {
    mockApi({ validate_timestamps: false });
    renderCard();
    expect(await screen.findByText("Set by your administrator: Off")).toBeTruthy();
    const select = within(field("Validate timestamps")).getByRole("combobox");
    expect(select.hasAttribute("disabled")).toBe(true);
    expect(within(field("OPcache")).getByRole("combobox").hasAttribute("disabled")).toBe(false);
  });

  it("a save leaves the administrator's values out", async () => {
    mockApi({ memory_consumption_mb: 999, validate_timestamps: false, max_accelerated_files: 100000 }, { enable: true });
    renderCard();
    await screen.findByText("Set by your administrator: Off");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(mocked.put).toHaveBeenCalled());
    const [url, body] = mocked.put.mock.calls[0];
    expect(url).toBe("/me/php-opcache");
    // The tenant's own choice goes; the administrator-owned read-only field and
    // the sizes the tenant did not choose are not sent.
    expect(body.enable).toBe(true);
    expect(body.validate_timestamps).toBeNull();
    expect(body.memory_consumption_mb).toBeNull();
    expect(body.max_accelerated_files).toBeNull();
    expect(body.php_version).toBe("8.4");
  });

  // The account's own bound is 512 MB; an administrator value replaces it.
  const memoryLabels = async (admin: Partial<Vals>, waitFor_: string) => {
    mockApi(admin);
    renderCard();
    await screen.findByText(waitFor_);
    fireEvent.mouseDown(within(field("Memory")).getByRole("combobox"));
    await waitFor(() => expect(document.querySelectorAll(".ant-select-item-option").length).toBeGreaterThan(1));
    return Array.from(document.querySelectorAll(".ant-select-item-option")).map((e) => e.textContent);
  };

  it("without an administrator value, memory options end at 512 MB", async () => {
    mockApi({});
    renderCard();
    await screen.findByText("OPcache");
    fireEvent.mouseDown(within(field("Memory")).getByRole("combobox"));
    await waitFor(() => expect(screen.getAllByText("512 MB").length).toBeGreaterThan(0));
    expect(screen.queryByText("768 MB")).toBeNull();
    expect(screen.queryByText("1 GB")).toBeNull();
  });

  it("steps up to an administrator value of 2048", async () => {
    const labels = await memoryLabels({ memory_consumption_mb: 2048 }, "Your administrator allows up to 2048 MB");
    expect(labels).toEqual(expect.arrayContaining(["768 MB", "1 GB", "1.5 GB", "2 GB"]));
    expect(labels).not.toContain("3 GB");
    expect(labels).not.toContain("4 GB");
  });

  it("ends at an administrator value that is not a preset", async () => {
    const labels = await memoryLabels({ memory_consumption_mb: 1000 }, "Your administrator allows up to 1000 MB");
    expect(labels.slice(-2)).toEqual(["768 MB", "1000 MB"]);
  });
});
