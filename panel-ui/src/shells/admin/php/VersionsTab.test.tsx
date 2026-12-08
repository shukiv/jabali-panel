// GH #2242: the PHP Manager warning had an X, but closing it lasted only until
// the next page load. Closed must stay closed in this browser.
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { apiClient } from "../../../apiClient";
import { VersionsTab } from "./VersionsTab";

vi.mock("../../../apiClient", () => ({
  apiClient: {
    get: vi.fn().mockResolvedValue({ data: { default_version: "8.3", versions: [] } }),
    post: vi.fn(),
  },
}));

const WARNING = "Modifying PHP versions can cause server downtime";

describe("VersionsTab warning (GH #2242)", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  it("shows the warning in full on the first visit", async () => {
    render(<VersionsTab />);
    expect(await screen.findByText(WARNING)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /hide/i })).toBeInTheDocument();
  });

  it("stays closed after the page is loaded again", async () => {
    const first = render(<VersionsTab />);
    await screen.findByText(WARNING);
    fireEvent.click(screen.getByRole("button", { name: /close/i }));
    expect(screen.queryByText(WARNING)).not.toBeInTheDocument();
    first.unmount();

    render(<VersionsTab />);
    await screen.findByRole("table");
    expect(screen.queryByText(WARNING)).not.toBeInTheDocument();
  });
});

describe("VersionsTab system PHP command version", () => {
  beforeEach(() => {
    window.localStorage.clear();
    vi.mocked(apiClient.get).mockReset();
  });

  it("shows the server's system PHP command version", async () => {
    vi.mocked(apiClient.get).mockResolvedValueOnce({
      data: { default_version: "8.5", system_cli_version: "8.4", versions: [] },
    });
    render(<VersionsTab />);
    expect(await screen.findByText(/PHP 8\.4/)).toBeInTheDocument();
  });

  it("omits the system PHP command line when the version is missing", async () => {
    vi.mocked(apiClient.get).mockResolvedValueOnce({
      data: { default_version: "8.5", versions: [] },
    });
    render(<VersionsTab />);
    await screen.findByRole("table");
    expect(screen.queryByText(/PHP 8\.4/)).not.toBeInTheDocument();
  });
});

// GH #2698: "set as default" asks first. The move of existing accounts is an
// opt-in checkbox, unchecked by default.
describe("VersionsTab set default (GH #2698)", () => {
  const status = {
    default_version: "8.4",
    default_accounts: { "8.4": 3 },
    versions: [
      { version: "8.4", installed: true, fpm_running: true, workers_running: 1, workers_total: 1 },
      { version: "8.6", installed: true, fpm_running: true, workers_running: 0, workers_total: 0 },
    ],
  };

  beforeEach(() => {
    window.localStorage.clear();
    vi.mocked(apiClient.post).mockReset();
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: status });
  });

  const openPrompt = async () => {
    render(<VersionsTab />);
    fireEvent.click((await screen.findAllByRole("button", { name: /set default/i }))[0]);
    return screen.findByRole("dialog");
  };

  it("leaves existing accounts alone unless the box is ticked", async () => {
    vi.mocked(apiClient.post).mockResolvedValueOnce({ data: { default_version: "8.6" } });
    const dialog = await openPrompt();
    expect(within(dialog).getByRole("checkbox")).not.toBeChecked();
    expect(within(dialog).getByText(/switch the 3 accounts now on PHP 8.4 to PHP 8.6/)).toBeInTheDocument();

    fireEvent.click(within(dialog).getByRole("button", { name: /set default/i }));
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/admin/php/versions/8.6/default", { move_existing: false }),
    );
  });

  it("sends move_existing when the box is ticked", async () => {
    vi.mocked(apiClient.post).mockResolvedValueOnce({
      data: { default_version: "8.6", moved: [{ user_id: "u1", username: "one", pool_id: "p1" }], skipped: [] },
    });
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: status });
    const dialog = await openPrompt();
    fireEvent.click(within(dialog).getByRole("checkbox"));
    fireEvent.click(within(dialog).getByRole("button", { name: /set default/i }));
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/admin/php/versions/8.6/default", { move_existing: true }),
    );
  });

  it("hides the box when no account is on the current default", async () => {
    vi.mocked(apiClient.get).mockReset();
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: { ...status, default_accounts: {} } });
    const dialog = await openPrompt();
    expect(within(dialog).queryByRole("checkbox")).not.toBeInTheDocument();
  });
});
