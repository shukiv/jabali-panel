// ExchangeCard.test.tsx — Server Settings → Email: the server-wide Exchange
// switch loads off, saves the flag, and its tip tells admins about app passwords.
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), patch: vi.fn() },
}));

const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));
vi.mock("../../../lib/feedback", () => ({
  feedback: { message: { success: toast.success, error: toast.error, info: vi.fn(), warning: vi.fn() } },
}));

import { apiClient } from "../../../apiClient";
import { ExchangeCard } from "./ExchangeCard";

const mockGet = apiClient.get as ReturnType<typeof vi.fn>;
const mockPatch = apiClient.patch as ReturnType<typeof vi.fn>;

describe("ExchangeCard", () => {
  beforeEach(() => vi.clearAllMocks());

  it("is off when the server has not turned it on", async () => {
    mockGet.mockResolvedValue({ data: {} });
    render(<ExchangeCard />);
    const sw = await screen.findByRole("switch", { name: "Exchange (Outlook, ActiveSync)" });
    expect(sw).not.toBeChecked();
  });

  it("saves the switch", async () => {
    mockGet.mockResolvedValue({ data: { mail_exchange_enabled: false } });
    mockPatch.mockResolvedValue({ data: {} });
    render(<ExchangeCard />);
    const sw = await screen.findByRole("switch", { name: "Exchange (Outlook, ActiveSync)" });
    fireEvent.click(sw);
    await waitFor(() => expect(mockPatch).toHaveBeenCalledWith("/admin/settings", { mail_exchange_enabled: true }));
    await waitFor(() => expect(sw).toBeChecked());
    expect(toast.success).toHaveBeenCalled();
  });

  it("stays off when the server refuses", async () => {
    mockGet.mockResolvedValue({ data: { mail_exchange_enabled: false } });
    mockPatch.mockRejectedValue(new Error("exchange_apply_failed"));
    render(<ExchangeCard />);
    const sw = await screen.findByRole("switch", { name: "Exchange (Outlook, ActiveSync)" });
    fireEvent.click(sw);
    await waitFor(() => expect(toast.error).toHaveBeenCalled());
    expect(sw).not.toBeChecked();
  });

  it("explains what it turns on and the app-password need", async () => {
    mockGet.mockResolvedValue({ data: { mail_exchange_enabled: true } });
    render(<ExchangeCard />);
    fireEvent.mouseEnter(await screen.findByLabelText("What Exchange turns on"));
    expect(await screen.findByText(/MAPI over HTTP/)).toBeInTheDocument();
    expect(screen.getByText(/app password/)).toBeInTheDocument();
  });
});
