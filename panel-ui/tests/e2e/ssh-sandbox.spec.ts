// Shell Sandbox settings on the SSH & FTP tab, with all API calls mocked.
import { admin, mockApi, signIn, test, expect } from "./fixtures";
import type { Page } from "@playwright/test";

const baseSettings = {
  id: 1,
  hostname: "jabali-panel.local",
  public_ipv4: "10.0.0.1",
  public_ipv6: "",
  ns1_name: "ns1.jabali-panel.local",
  ns1_ipv4: "10.0.0.1",
  ns2_name: "ns2.jabali-panel.local",
  ns2_ipv4: "10.0.0.2",
  admin_email: "admin@jabali-panel.local",
  timezone: "UTC",
  ssh_port: 22,
  ssh_password_auth: false,
  ssh_user_password_auth: false,
  ssh_sandbox_mode: "bubblewrap",
  default_nspawn_image_version: "",
  ssh_sandbox_syslog: false,
  disk_quota_enabled: false,
  bandwidth_quota_enforce_enabled: false,
  upload_max_size_mb: 100,
  postgres_enabled: false,
  postgres_max_connections_per_user: 5,
  updated_at: "2026-01-01T00:00:00Z",
};

const fakeImages = [
  { name: "debian-13-v1" },
  { name: "debian-13-v2" },
];

async function setupSettingsMocks(page: Page, overrides: Partial<typeof baseSettings> = {}) {
  const settings = { ...baseSettings, ...overrides };

  await page.route("**/admin/settings", async (route) => {
    if (route.request().method() === "GET") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(settings),
      });
    }
    if (route.request().method() === "PATCH") {
      const patch = route.request().postDataJSON() as Record<string, unknown>;
      Object.assign(settings, patch);
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(settings),
      });
    }
    return route.continue();
  });

  await page.route("**/api/v1/system/nspawn-images", async (route) => {
    return route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ images: fakeImages }),
    });
  });

  // Stub other settings-page sub-endpoints so they don't ECONNREFUSED
  await page.route("**/admin/settings/dns*", async (route) =>
    route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(settings) }),
  );
  await page.route("**/admin/settings/storage*", async (route) =>
    route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(settings) }),
  );
  await page.route("**/admin/panel-cert", async (route) =>
    route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ status: "none" }) }),
  );
}

test.describe("M13: SSH shell sandbox — Server Settings", () => {
  test("Shell Sandbox section renders on the SSH & FTP tab", async ({ page }) => {
    await mockApi(page, { me: admin });
    await setupSettingsMocks(page);

    await signIn(page, admin);
    await page.goto("/jabali-admin/settings");
    await page.waitForLoadState("networkidle");
    await page.getByRole("tab", { name: "SSH & FTP" }).click();

    await expect(page.getByText("Shell Sandbox")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(/mode change applies on the next SSH connect/i)).toBeVisible();

    // Sandbox Mode label + select widget
    await expect(page.getByText("Sandbox Mode")).toBeVisible();
  });

  test("Bubblewrap mode is pre-selected when settings say bubblewrap", async ({ page }) => {
    await mockApi(page, { me: admin });
    await setupSettingsMocks(page, { ssh_sandbox_mode: "bubblewrap" });

    await signIn(page, admin);
    await page.goto("/jabali-admin/settings");
    await page.waitForLoadState("networkidle");
    await page.getByRole("tab", { name: "SSH & FTP" }).click();

    // The Select for ssh_sandbox_mode should display the bubblewrap option text
    await expect(page.getByText("Shell Sandbox")).toBeVisible({ timeout: 15_000 });
    const modeSelect = page.locator(".ant-select").filter({ hasText: /bubblewrap/i }).first();
    await expect(modeSelect).toBeVisible();
  });

  // ADR-0177: the sandbox log socket is an opt-in, off until the admin
  // turns it on; saving sends it with the rest of the SSH settings.
  test("Sandbox log switch is off by default and saves when turned on", async ({ page }) => {
    let patchBody: Record<string, unknown> | null = null;
    await mockApi(page, { me: admin });
    await setupSettingsMocks(page);
    await page.route("**/admin/settings", async (route) => {
      if (route.request().method() === "PATCH") {
        patchBody = route.request().postDataJSON() as Record<string, unknown>;
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ ...baseSettings, ...patchBody }),
        });
      }
      return route.fallback();
    });

    await signIn(page, admin);
    await page.goto("/jabali-admin/settings");
    await page.waitForLoadState("networkidle");
    await page.getByRole("tab", { name: "SSH & FTP" }).click();

    const sw = page.getByRole("switch", { name: "Log PHP Defense blocks from the sandbox" });
    await expect(sw).toBeVisible({ timeout: 15_000 });
    await expect(sw).toHaveAttribute("aria-checked", "false");
    await sw.click();
    await expect(sw).toHaveAttribute("aria-checked", "true");

    await page.getByRole("button", { name: /Save/ }).first().click();
    await expect.poll(() => patchBody?.ssh_sandbox_syslog, { timeout: 10_000 }).toBe(true);
  });

  // Keep the existing skip for the image dropdown's Playwright stability failure.
  test.skip("Default nspawn image selector is populated from the API", async ({ page }) => {
    await mockApi(page, { me: admin });
    await setupSettingsMocks(page);

    await signIn(page, admin);
    await page.goto("/jabali-admin/settings?tab=ssh");

    const imageSelector = page
      .locator(".ant-form-item")
      .filter({ hasText: "Default nspawn Image" })
      .locator(".ant-select");
    await expect(imageSelector).not.toHaveClass(/ant-select-disabled/);
    await imageSelector.click();

    const options = page.locator(".ant-select-dropdown:visible .ant-select-item-option");
    await expect(options.filter({ hasText: /^debian-13-v1$/ })).toBeVisible();
    await expect(options.filter({ hasText: /^debian-13-v2$/ })).toBeVisible();
  });

  test("Stored nspawn warns about SSH logins and can be switched to Bubblewrap", async ({ page }) => {
    await mockApi(page, { me: admin });
    await setupSettingsMocks(page, { ssh_sandbox_mode: "nspawn" });

    await signIn(page, admin);
    await page.goto("/jabali-admin/settings?tab=ssh");

    const warning = page.getByRole("alert").filter({ hasText: "SSH logins are refused in nspawn mode" });
    await expect(warning).toBeVisible();
    await expect(warning).toContainText("Choose Bubblewrap and save to restore SSH logins.");

    const modeSelector = page
      .locator(".ant-form-item")
      .filter({ hasText: "Sandbox Mode" })
      .locator(".ant-select");
    await expect(modeSelector).not.toHaveClass(/ant-select-disabled/);
    await modeSelector.click();

    const options = page.locator(".ant-select-dropdown:visible .ant-select-item-option");
    const nspawnOption = options.filter({ hasText: "systemd-nspawn (not available yet)" });
    await expect(nspawnOption).toBeVisible();
    await expect(nspawnOption).toHaveAttribute("aria-disabled", "true");
    await options.filter({ hasText: /^Bubblewrap/ }).click();
    await expect(warning).toBeHidden();

    const [response] = await Promise.all([
      page.waitForResponse((res) =>
        res.url().endsWith("/admin/settings") && res.request().method() === "PATCH",
      ),
      page.getByRole("button", { name: "Save Settings", exact: true }).click(),
    ]);
    expect(response.ok()).toBe(true);
    expect(response.request().postDataJSON()).toMatchObject({ ssh_sandbox_mode: "bubblewrap" });
  });
});
