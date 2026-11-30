// The free-hostname card reads what the server holds: after an IP move it
// warns and offers a claim for the new address; a name the panel no longer
// uses can be released; a name the panel uses cannot (switch first).
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { FreeHostnameCard } from "./FreeHostnameCard";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), post: vi.fn() },
}));

import { apiClient } from "../../../apiClient";

const mocked = apiClient as unknown as {
  get: ReturnType<typeof vi.fn>;
  post: ReturnType<typeof vi.fn>;
};

function status(over: Record<string, unknown>) {
  return {
    data: {
      registered: true,
      fqdn: "182-54-236-125.jabalihosted.com",
      hostname: "182-54-236-125.jabalihosted.com",
      public_ipv4: "182.54.236.125",
      label_ipv4: "182.54.236.125",
      in_use: true,
      used_by: ["panel hostname"],
      ip_moved: false,
      ...over,
    },
  };
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("FreeHostnameCard", () => {
  it("in use on the same address: active, no claim form, no release", async () => {
    mocked.get.mockResolvedValue(status({}));
    render(<FreeHostnameCard />);
    expect(await screen.findByText("This panel uses 182-54-236-125.jabalihosted.com")).toBeTruthy();
    expect(screen.getByText("active")).toBeTruthy();
    expect(screen.queryByText("Send verification code")).toBeNull();
    expect(screen.queryByRole("button", { name: /Release/ })).toBeNull();
  });

  it("after an IP move: warns and offers a claim for the new address", async () => {
    mocked.get.mockResolvedValue(status({ public_ipv4: "182.54.236.148", ip_moved: true }));
    mocked.post.mockResolvedValue({ data: { ok: true } });
    render(<FreeHostnameCard />);
    expect(
      await screen.findByText(
        "182-54-236-125.jabalihosted.com points at 182.54.236.125, but this server's public IPv4 is now 182.54.236.148",
      ),
    ).toBeTruthy();
    expect(screen.getByText("address changed")).toBeTruthy();
    fireEvent.change(screen.getByPlaceholderText("you@example.com"), { target: { value: "op@example.com" } });
    fireEvent.click(screen.getByText("Send verification code"));
    expect(await screen.findByText("Claim for the new address")).toBeTruthy();
    // The panel still uses the old name, so it cannot be released yet.
    expect(screen.queryByRole("button", { name: /Release/ })).toBeNull();
  });

  it("not used by the panel: releases after a confirm, then reloads", async () => {
    mocked.get
      .mockResolvedValueOnce(status({ hostname: "panel.example.com", in_use: false, used_by: undefined }))
      .mockResolvedValueOnce({ data: { registered: false, hostname: "panel.example.com", in_use: false, ip_moved: false } });
    mocked.post.mockResolvedValue({ data: { ok: true, released: "182-54-236-125.jabalihosted.com" } });
    render(<FreeHostnameCard />);
    fireEvent.click(await screen.findByRole("button", { name: /Release 182-54-236-125\.jabalihosted\.com/ }));
    fireEvent.click(await screen.findByRole("button", { name: "OK" }));
    await waitFor(() => expect(mocked.post).toHaveBeenCalledWith("/admin/settings/free-hostname/release", { previous: false }));
    await waitFor(() => expect(screen.getByText("Send verification code")).toBeTruthy());
  });

  it("mail still under the name: no release, says what uses it", async () => {
    mocked.get.mockResolvedValue(status({ hostname: "panel.example.com", in_use: false, used_by: ["mail hostname"] }));
    render(<FreeHostnameCard />);
    expect(await screen.findByText(/Still used by: mail hostname/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Release/ })).toBeNull();
  });

  it("a replaced name not released yet: releases it with previous", async () => {
    mocked.get.mockResolvedValue(
      status({
        fqdn: "182-54-236-148.jabalihosted.com",
        hostname: "182-54-236-148.jabalihosted.com",
        previous: { fqdn: "182-54-236-125.jabalihosted.com" },
      }),
    );
    mocked.post.mockResolvedValue({ data: { ok: true, released: "182-54-236-125.jabalihosted.com" } });
    render(<FreeHostnameCard />);
    expect(await screen.findByText("182-54-236-125.jabalihosted.com was replaced and is not released yet")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /Release 182-54-236-125\.jabalihosted\.com/ }));
    fireEvent.click(await screen.findByRole("button", { name: "OK" }));
    await waitFor(() =>
      expect(mocked.post).toHaveBeenCalledWith("/admin/settings/free-hostname/release", { previous: true }),
    );
  });

  it("status unavailable: falls back to the panel hostname", async () => {
    mocked.get
      .mockRejectedValueOnce(new Error("agent down"))
      .mockResolvedValueOnce({ data: { hostname: "182-54-236-125.jabalihosted.com" } });
    render(<FreeHostnameCard />);
    expect(await screen.findByText("active")).toBeTruthy();
    expect(mocked.get).toHaveBeenLastCalledWith("/admin/settings");
    expect(screen.queryByText("Send verification code")).toBeNull();
    expect(screen.queryByRole("button", { name: /Release/ })).toBeNull();
  });
});
