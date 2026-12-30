import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { App } from "antd";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";

import { AdminSecurityCrowdsec } from "./AdminSecurityCrowdsec";

vi.mock("../../../apiClient", () => ({
  apiClient: {
    get: vi.fn(async (url: string) => {
      if (url.endsWith("/appsec/geoblock")) return { data: { mode: "deny", countries: ["RU", "KP"] } };
      if (url.endsWith("/decisions")) return { data: { decisions: [] } };
      if (url.endsWith("/hub") || url.endsWith("/alerts")) return { data: { items: [] } };
      throw new Error(`Unexpected GET ${url}`);
    }),
  },
}));

async function openBlockCountry() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/jabali-admin/security?tab=crowdsec&sub=appsec"]}>
        <App>
          <AdminSecurityCrowdsec />
        </App>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  const panel = screen.getByRole("tabpanel", { name: "Block Country" });
  await within(panel).findByText("Mode:");
  return panel;
}

describe("CrowdSec Block Country", () => {
  it("names the whole server and explains coverage, exceptions and modes", async () => {
    const card = within(await openBlockCountry());
    expect(card.getByText("Block Country (whole server)")).toBeVisible();
    const paragraphs = [
      "Blocks web requests (HTTP and HTTPS) from the countries you choose: the websites on this " +
        "server, this panel and its API, webmail, phpMyAdmin, Adminer and WebDAV. A blocked visitor " +
        "gets an error page (HTTP 403).",
      "It does not block SSH, SFTP, FTP, email (SMTP, IMAP, POP3) or DNS: those still accept " +
        "connections from every country. An IP address that CrowdSec bans is blocked on every port, " +
        "whatever its country.",
      "Let's Encrypt checks always get through, so certificates keep renewing. A country on the " +
        "country exemption (Allowlist tab) is never blocked, even if you choose it here. A country on " +
        "the exemption list also skips the web application firewall (and its bot challenge, if turned on) and " +
        "CrowdSec's attack detection, " +
        "and its addresses are never banned. Use it only for a country you must never block.",
      "Deny-list: the countries you choose are blocked. Allow-list: only the countries you choose get " +
        "through, and every other country is blocked.",
    ];
    for (const text of paragraphs) {
      expect(card.getByText(text)).toBeVisible();
    }
  });

  it("warns admins about locking themselves out before the mode controls", async () => {
    const card = within(await openBlockCountry());
    const warning = card.getByRole("alert");
    expect(warning).toHaveTextContent(
      "Blocking your own country blocks you from this panel too. Add your IP address on the Allowlist tab first.",
    );
    expect(warning).toAppearBefore(card.getByText("Mode:"));
  });

  it("omits the old setup instructions", async () => {
    expect(await openBlockCountry()).not.toHaveTextContent(/runbook|HTTP-layer|nginx edge/i);
  });
});
