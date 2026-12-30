// GH #3007: the connection note says the account's own login connects over
// SFTP with an SSH key, not over FTPS, whether or not the FTP server is on.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import en from "../../../locales/en/common.json";
import { UserFtpAccountsPage } from "./UserFtpAccountsPage";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (k: string) => k }) }));
vi.mock("../../../identity", () => ({ getIdentity: vi.fn().mockResolvedValue({ username: "alice" }) }));
vi.mock("../../../apiClient", () => ({
  listFtpAccounts: vi.fn().mockResolvedValue({ data: [], total: 0 }),
  createFtpAccount: vi.fn(),
  updateFtpAccount: vi.fn(),
  resetFtpAccountPassword: vi.fn(),
  deleteFtpAccount: vi.fn(),
}));
const caps = vi.hoisted(() => ({ ftp: true }));
vi.mock("../../../hooks/useServerCapabilities", () => ({
  useServerCapabilities: () => ({ data: { ftp_server_enabled: caps.ftp } }),
}));

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <UserFtpAccountsPage />
      </App>
    </QueryClientProvider>,
  );
}

describe("UserFtpAccountsPage connection note", () => {
  it("shows the main-login line with FTPS on", () => {
    caps.ftp = true;
    renderPage();
    expect(screen.getByText("ftpaccounts.main_login_line")).toBeInTheDocument();
  });

  it("shows the main-login line with FTP off", () => {
    caps.ftp = false;
    renderPage();
    expect(screen.getByText("ftpaccounts.main_login_line")).toBeInTheDocument();
  });

  it("has the English wording", () => {
    expect(en.ftpaccounts.main_login_line).toBe(
      "Your account's own login connects over SFTP (port 22) with an SSH key, not over FTPS. FTPS is for the accounts listed here.",
    );
  });
});
