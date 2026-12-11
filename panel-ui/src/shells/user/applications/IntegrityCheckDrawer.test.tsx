// IntegrityCheckDrawer.test.tsx: the drawer against the wire shape of
// applications_integrity_test.go, with the real AntD Drawer/Table. Only
// apiClient is mocked.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { IntegrityCheckDrawer, visibleName } from "./IntegrityCheckDrawer";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), post: vi.fn() },
}));

import { apiClient } from "../../../apiClient";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  post: ReturnType<typeof vi.fn>;
};

function renderDrawer() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <IntegrityCheckDrawer install={{ id: "inst1", domain_name: "example.com", subdirectory: "" }} onClose={() => {}} />
      </App>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("IntegrityCheckDrawer", () => {
  it("shows that no check has run, and starts one", async () => {
    mocked.get.mockResolvedValue({ data: { run: null } });
    mocked.post.mockResolvedValue({ data: { run: { id: "r1", state: "running" } } });
    renderDrawer();

    await screen.findByText("No check has run yet");
    expect(mocked.get).toHaveBeenCalledWith("/applications/inst1/integrity-check");
    fireEvent.click(screen.getByRole("button", { name: "Run check" }));
    await waitFor(() => expect(mocked.post).toHaveBeenCalledWith("/applications/inst1/integrity-check"));
  });

  it("lists changed core files, plugin statuses and what checksums don't cover", async () => {
    mocked.get.mockResolvedValue({
      data: {
        run: {
          id: "r1",
          state: "done",
          finished_at: "2026-12-10T10:00:00Z",
          result: {
            version: "7.2",
            locale: "he_IL",
            core_status: "changed",
            core_locale_fallback: true,
            core_checked: 1890,
            core: [{ path: "wp-includes/x\u202egpj.php", issue: "unexpected" }],
            plugins: [
              { slug: "akismet", version: "5.7.2", source: "wordpress.org", status: "ok", checked: 34 },
              { slug: "paid-thing", version: "2.0", status: "unverified", reason: "not_on_wordpress_org", checked: 0 },
            ],
            mu_plugins: ["loader.php"],
            drop_ins: null,
            plugin_files: [],
            themes: ["twentytwentyfive"],
          },
        },
      },
    });
    renderDrawer();

    await screen.findByText("Some files differ from WordPress.org");
    expect(screen.getByText("wp-includes/x\\u202egpj.php")).toBeTruthy();
    expect(screen.getByText("Not part of WordPress")).toBeTruthy();
    expect(screen.getByText("34 files checked")).toBeTruthy();
    expect(screen.getByText(/WordPress.org has no checksums for this plugin and version/)).toBeTruthy();
    expect(screen.getByText("loader.php")).toBeTruthy();
    expect(screen.getByText("twentytwentyfive")).toBeTruthy();
    expect(screen.getByText(/compared with en_US/)).toBeTruthy();
  });

  it("says when plugins could not be verified, even with clean files", async () => {
    mocked.get.mockResolvedValue({
      data: {
        run: {
          id: "r1",
          state: "done",
          result: {
            version: "7.2",
            core_status: "ok",
            core_checked: 1890,
            core: [],
            plugins: [
              { slug: "akismet", version: "5.7.2", status: "ok", checked: 34 },
              { slug: "renamed", version: "9.9", status: "unverified", reason: "not_on_wordpress_org", checked: 0 },
            ],
            mu_plugins: null,
            drop_ins: null,
            plugin_files: null,
            themes: null,
          },
        },
      },
    });
    renderDrawer();
    await screen.findByText("WordPress and 1 plugin match WordPress.org");
    expect(screen.getByText(/1 plugin could not be verified/)).toBeTruthy();
  });

  it("shows why a check failed", async () => {
    mocked.get.mockResolvedValue({ data: { run: { id: "r1", state: "failed", error: "fetch the WordPress checksums from WordPress.org: timeout" } } });
    renderDrawer();
    await screen.findByText("The check failed");
    expect(screen.getByText(/WordPress.org: timeout/)).toBeTruthy();
  });
});

describe("visibleName", () => {
  it("escapes control and format characters only", () => {
    expect(visibleName("a\u202eb\x1b.php")).toBe("a\\u202eb\\u001b.php");
    expect(visibleName("עברית/plugin.php")).toBe("עברית/plugin.php");
  });
});
