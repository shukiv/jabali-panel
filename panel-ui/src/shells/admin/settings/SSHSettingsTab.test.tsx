import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";
import { apiClient } from "../../../apiClient";
import { ServerSettingsPage } from "./ServerSettingsPage";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn(), patch: vi.fn() },
}));
vi.mock("./FtpServerCard", () => ({ FtpServerCard: () => null }));
vi.mock("./NspawnImagesCard", () => ({ NspawnImagesCard: () => null }));

const warning = "SSH logins are refused in nspawn mode";

function renderSSHSettings(mode: "bubblewrap" | "nspawn") {
  const settings = { ssh_port: 22, ssh_sandbox_mode: mode };
  vi.mocked(apiClient.get)
    .mockResolvedValueOnce({ data: settings })
    .mockResolvedValueOnce({ data: { images: [] } });
  vi.mocked(apiClient.patch).mockResolvedValue({
    data: { ...settings, ssh_sandbox_mode: "bubblewrap" },
  });
  render(
    <MemoryRouter initialEntries={["/jabali-admin/settings?tab=ssh"]}>
      <ServerSettingsPage />
    </MemoryRouter>,
  );
}

describe("Shell Sandbox settings", () => {
  it("disables the nspawn option on a server using Bubblewrap", async () => {
    renderSSHSettings("bubblewrap");
    const field = await screen.findByLabelText("Sandbox Mode");
    await waitFor(() => expect(field).toBeEnabled());

    fireEvent.mouseDown(field);
    const option = await screen.findByText(/systemd-nspawn/, {
      selector: ".ant-select-item-option-content",
    });
    expect(option.closest(".ant-select-item-option")).toHaveAttribute("aria-disabled", "true");
    expect(screen.queryByText(warning)).not.toBeInTheDocument();
  });

  it("warns on stored nspawn and saves a switch to Bubblewrap", async () => {
    renderSSHSettings("nspawn");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(warning);
    expect(alert).toHaveTextContent("Choose Bubblewrap and save to restore SSH logins.");

    const field = screen.getByLabelText("Sandbox Mode");
    await waitFor(() => expect(field).toBeEnabled());
    fireEvent.mouseDown(field);
    fireEvent.click(await screen.findByText(/^Bubblewrap \(default/, {
      selector: ".ant-select-item-option-content",
    }));
    await waitFor(() => expect(screen.queryByText(warning)).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: "Save Settings" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledWith(
      "/admin/settings",
      expect.objectContaining({ ssh_sandbox_mode: "bubblewrap" }),
    ));
  });
});
