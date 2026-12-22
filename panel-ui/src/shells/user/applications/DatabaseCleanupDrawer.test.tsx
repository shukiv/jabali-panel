import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { apiClient } from "../../../apiClient";
import { ThemeModeProvider } from "../../../theme/ThemeModeContext";
import { DatabaseCleanupDrawer } from "./DatabaseCleanupDrawer";
import { UserApplicationList } from "./UserApplicationList";

const session = vi.hoisted(() => ({ admin: false, kind: "" }));
vi.mock("../../../auth/AuthContext", () => ({ useAuth: () => ({ user: { isAdmin: session.admin } }) }));
vi.mock("../../../impersonation", () => ({ getActAs: () => session.kind ? { kind: session.kind } : null }));
vi.mock("../../../apiClient", () => ({ apiClient: { get: vi.fn(), post: vi.fn() } }));
vi.mock("./InstallApplicationModal", () => ({ InstallApplicationModal: () => null }));
vi.mock("./MigrateRemoteDrawer", () => ({ MigrateRemoteDrawer: () => null }));
vi.mock("./CloneApplicationModal", () => ({ CloneApplicationModal: () => null }));
vi.mock("./CacheSettingsDrawer", () => ({ CacheSettingsDrawer: () => null }));

const install = { id: "inst1", domain_name: "example.com", subdirectory: "", app_type: "wordpress", status: "ready" };
const base = "/applications/inst1/db-clean";
const excerpt = '<script src="https://evil.example/x.js"></script>';
const plan = {
  plan_id: "01JZ0000000000000000000001",
  truncated: true,
  items: [
    { id: "post:5@evil.example", kind: "post", action: "fix", host: "evil.example", old_excerpt: excerpt },
    { id: "option:banner", kind: "option", action: "fix", host: "evil.example", new_excerpt: "updated" },
    { id: "post:6", kind: "post", action: "manual", host: "evil.example", reason: "<iframe></iframe>" },
    { id: "option:home", kind: "site_url", action: "fix", host: "" },
  ],
};
const runID = "01JZ0000000000000000000002";
const applied = {
  result: { run_id: runID, applied: ["option:banner"], skipped: ["post:5@evil.example"], skip_reasons: { "post:5@evil.example": "value changed" } },
  cache_steps: [{ step: "object_cache", ok: false, detail: "object cache present: flush it" }],
};

const post = vi.mocked(apiClient.post);
beforeEach(() => {
  vi.resetAllMocks();
  post.mockResolvedValueOnce({ data: plan });
});

function renderWithClient(element: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <ThemeModeProvider>
      <QueryClientProvider client={client}>
        <MemoryRouter>{element}</MemoryRouter>
      </QueryClientProvider>
    </ThemeModeProvider>,
  );
}

async function createPlan() {
  renderWithClient(<DatabaseCleanupDrawer install={install} onClose={() => {}} />);
  fireEvent.click(screen.getByRole("button", { name: "Create plan" }));
  await screen.findByText("Apply picked items");
  expect(post).toHaveBeenCalledWith(base + "/plan", {}, { timeout: 150_000 });
}

async function confirmApply() {
  fireEvent.click(screen.getByRole("button", { name: "Apply" }));
  expect(post).toHaveBeenCalledTimes(1);
  fireEvent.click(await screen.findByRole("button", { name: "Confirm changes" }));
  await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
}

describe("Database cleanup", () => {
  it("renders database markup as literal text and warns about a truncated plan", async () => {
    await createPlan();
    expect(screen.getByText(excerpt)).toBeInTheDocument();
    expect(screen.getByText("<iframe></iframe>")).toBeInTheDocument();
    expect(document.querySelector("script,iframe")).toBeNull();
    expect(screen.getByText(/first 200 items/)).toBeInTheDocument();
    expect(screen.getByText(/30 minutes/)).toBeInTheDocument();
  });

  it("counts only removable elements and submits the selected host", async () => {
    post.mockResolvedValueOnce({ data: applied });
    await createPlan();
    fireEvent.click(screen.getByRole("checkbox", { name: /evil.example.*\(2\)/ }));
    await confirmApply();
    expect(post).toHaveBeenLastCalledWith(base + "/apply", { plan_id: plan.plan_id, hosts: ["evil.example"] }, expect.anything());
    expect(await screen.findByText("value changed")).toBeInTheDocument();
    expect(screen.getByText("object cache present: flush it")).toBeInTheDocument();
  });

  it("submits only selected fixes in item mode", async () => {
    post.mockResolvedValueOnce({ data: applied });
    await createPlan();
    fireEvent.click(screen.getByRole("checkbox", { name: /evil.example/ }));
    fireEvent.click(screen.getByText("Apply picked items"));
    expect(screen.getByRole("checkbox", { name: "post:6" })).toBeDisabled();
    fireEvent.click(screen.getByRole("checkbox", { name: "option:banner" }));
    await confirmApply();
    expect(post).toHaveBeenLastCalledWith(base + "/apply", { plan_id: plan.plan_id, items: ["option:banner"] }, expect.anything());
  });

  it("submits all_fixes alone for the site address", async () => {
    post.mockResolvedValueOnce({ data: applied });
    await createPlan();
    fireEvent.click(screen.getByText("Fix site address only"));
    await confirmApply();
    expect(post).toHaveBeenLastCalledWith(base + "/apply", { plan_id: plan.plan_id, all_fixes: true }, expect.anything());
  });

  it("undoes the returned run and reports what was restored", async () => {
    post.mockResolvedValueOnce({ data: applied }).mockResolvedValueOnce({
      data: { result: { restored: ["option:banner"], skipped: [] }, cache_steps: [] },
    });
    await createPlan();
    fireEvent.click(screen.getByText("Fix site address only"));
    await confirmApply();
    fireEvent.click(await screen.findByRole("button", { name: "Undo this run" }));
    expect(await screen.findByText("Restored (1)")).toBeInTheDocument();
    expect(post).toHaveBeenLastCalledWith(base + "/undo", { run_id: runID }, expect.anything());
  });

  it.each([
    ["db_clean_failed", "The old values are kept as run " + runID + "."],
    ["db_clean_timeout", "The cleanup may still have finished. Create a new plan to see the current state."],
  ])("shows the full recovery message for %s", async (error, message) => {
    const detail = error === "db_clean_failed" ? message : undefined;
    post.mockRejectedValueOnce({ isAxiosError: true, response: { status: 422, data: { error, detail } } });
    await createPlan();
    fireEvent.click(screen.getByText("Fix site address only"));
    await confirmApply();
    expect(await screen.findByText(message)).toBeInTheDocument();
  });

  it.each([
    { admin: false, kind: "", visible: false },
    { admin: false, kind: "reseller", visible: false },
    { admin: false, kind: "admin", visible: true },
    { admin: true, kind: "", visible: true },
  ])("gates the row action for admin=$admin and act-as=$kind", async ({ admin, kind, visible }) => {
    session.admin = admin;
    session.kind = kind;
    vi.mocked(apiClient.get).mockResolvedValue({ data: { data: [install], total: 1 } });
    renderWithClient(<UserApplicationList />);
    fireEvent.click(await screen.findByRole("button", { name: "More actions" }));
    await screen.findByText("Check files");
    expect(Boolean(screen.queryByText("Database cleanup"))).toBe(visible);
  });
});
