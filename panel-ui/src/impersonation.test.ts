import { beforeEach, describe, expect, it, vi } from "vitest";

const { get, post, del, clear } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), del: vi.fn(), clear: vi.fn() }));
vi.mock("./apiClient", () => ({ apiClient: { get, post, delete: del } }));
vi.mock("./identity", () => ({ clearIdentity: clear }));
import { ACT_AS_KEY, getActAs, startCustomerImpersonation, startImpersonation, stopImpersonation } from "./impersonation";
import { impersonationExitPath } from "./components/ImpersonationBanner";

describe("impersonation kinds", () => {
  beforeEach(() => { sessionStorage.clear(); vi.clearAllMocks(); });
  it("starts a reseller customer grant and revokes it through the reseller endpoint", async () => {
    post.mockResolvedValue({ data: { id: "grant-r", target_username: "cust" } });
    await expect(startCustomerImpersonation("customer-id")).resolves.toEqual({ id: "grant-r", username: "cust", kind: "reseller" });
    expect(post).toHaveBeenCalledWith("/reseller/customers/customer-id/login-as");
    expect(JSON.parse(sessionStorage.getItem(ACT_AS_KEY) || "{}")).toMatchObject({ kind: "reseller" });
    await stopImpersonation();
    expect(del).toHaveBeenCalledWith("/reseller/impersonation/grant-r");
  });
  it("keeps admin impersonation on its endpoint", async () => {
    post.mockResolvedValue({ data: { id: "grant-a", target_username: "tenant" } });
    await startImpersonation("tenant-id");
    expect(getActAs()?.kind).toBe("admin");
    await stopImpersonation();
    expect(del).toHaveBeenCalledWith("/admin/impersonation/grant-a");
  });
  it("treats stored state without kind as legacy admin state", async () => {
    sessionStorage.setItem(ACT_AS_KEY, JSON.stringify({ id: "legacy", username: "tenant" }));
    expect(getActAs()).toEqual({ id: "legacy", username: "tenant", kind: "admin" });
    await stopImpersonation();
    expect(del).toHaveBeenCalledWith("/admin/impersonation/legacy");
  });
  it("returns a kind-specific banner exit target", () => {
    expect(impersonationExitPath("reseller")).toBe("/jabali-panel/customers");
    expect(impersonationExitPath("admin")).toBe("/jabali-admin/users");
  });
});
