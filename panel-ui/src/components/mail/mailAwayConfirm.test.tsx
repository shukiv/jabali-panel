import { cleanup, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import i18n from "../../i18n";
import { mailAwayContent } from "./mailAwayConfirm";

const body =
  "Mail for example.com no longer arrives on this server. Mail that reaches this server for it is refused, and mail sent from this server (websites, other accounts) goes to the domain's MX record.";

describe("mailAwayContent", () => {
  let previousLanguage = "en";

  beforeEach(async () => {
    previousLanguage = i18n.language;
    await i18n.changeLanguage("en");
  });

  afterEach(async () => {
    cleanup();
    await i18n.changeLanguage(previousLanguage);
  });

  it("renders the exact body with and without the managed DNS sentence", () => {
    const withDns = render(
      mailAwayContent({ domainLabel: "example.com", mailboxCount: 0, dnsRemoved: true }),
    );
    expect(withDns.container.textContent).toBe(
      `${body} The managed mail DNS records are removed.`,
    );
    withDns.unmount();

    const withoutDns = render(
      mailAwayContent({ domainLabel: "example.com", mailboxCount: 0, dnsRemoved: false }),
    );
    expect(withoutDns.container.textContent).toBe(body);
  });

  it("omits the kept paragraph when there are no mailboxes", () => {
    const { container } = render(
      mailAwayContent({ domainLabel: "example.com", mailboxCount: 0 }),
    );
    expect(container.textContent).toBe(body);
  });

  it("renders the singular kept paragraph for one mailbox", () => {
    const { container } = render(
      mailAwayContent({ domainLabel: "example.com", mailboxCount: 1 }),
    );
    expect(container.textContent).toContain(
      "1 mailbox on example.com is kept. It can still sign in, read its mail and send, but new mail for it no longer arrives here.",
    );
  });

  it("renders the plural kept paragraph for several mailboxes", () => {
    const { container } = render(
      mailAwayContent({ domainLabel: "example.com", mailboxCount: 3 }),
    );
    expect(container.textContent).toContain(
      "3 mailboxes on example.com are kept. They can still sign in, read their mail and send, but new mail for them no longer arrives here.",
    );
  });

  it("renders the unknown-count kept paragraph for null", () => {
    const { container } = render(
      mailAwayContent({ domainLabel: "example.com", mailboxCount: null }),
    );
    expect(container.textContent).toContain(
      "Mailboxes on example.com are kept. They can still sign in, read their mail and send, but new mail for them no longer arrives here.",
    );
  });

  it("uses this domain when no label is provided", () => {
    const { container } = render(mailAwayContent({ mailboxCount: null }));
    expect(container.textContent).toContain("Mail for this domain");
    expect(container.textContent).toContain(
      "Mailboxes on this domain are kept.",
    );
  });
});
