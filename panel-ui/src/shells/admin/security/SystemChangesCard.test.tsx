// SystemChangesCard.test.tsx — the "System changes" card on the admin Malware
// page: renders the audit-watch rows (area label, user, program, files and an
// "expected" tag with its reason) and sends the chosen area filter and time
// range to the audit/watch endpoint. Only apiClient is mocked.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", () => ({
  apiClient: { get: vi.fn() },
}));

import { apiClient } from "../../../apiClient";
import { SystemChangesCard } from "./SystemChangesCard";

const mocked = apiClient as unknown as { get: ReturnType<typeof vi.fn> };

const EVENTS = {
  events: [
    {
      time: "2026-12-22T10:00:00Z",
      key: "jabali_identity",
      user: "root",
      uid: 0,
      auid: 4294967295,
      exe: "/usr/sbin/useradd",
      comm: "useradd",
      paths: ["/etc/passwd"],
      success: true,
      expected: true,
      expected_reason: "account tool",
    },
    {
      time: "2026-12-22T09:00:00Z",
      key: "jabali_cron",
      user: "alice",
      uid: 1001,
      auid: 4294967295,
      exe: "/usr/bin/php8.3",
      comm: "php",
      paths: ["/etc/cron.d/backdoor"],
      success: true,
      expected: false,
    },
  ],
  truncated: false,
};

function renderCard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <SystemChangesCard />
    </QueryClientProvider>,
  );
}

const lastParams = () => {
  const call = mocked.get.mock.calls[mocked.get.mock.calls.length - 1];
  return { url: call[0] as string, params: call[1].params as Record<string, unknown> };
};

beforeEach(() => {
  mocked.get.mockReset();
  mocked.get.mockResolvedValue({ data: EVENTS });
});

describe("SystemChangesCard", () => {
  it("renders a row per event with area, user, program, files and the expected tag", async () => {
    renderCard();
    expect(await screen.findByText("/etc/passwd")).toBeInTheDocument();
    expect(screen.getByText("Accounts and passwords")).toBeInTheDocument();
    expect(screen.getByText("Scheduled jobs")).toBeInTheDocument();
    expect(screen.getByText("alice")).toBeInTheDocument();
    expect(screen.getByText("/usr/sbin/useradd")).toBeInTheDocument();
    expect(screen.getByText("/etc/cron.d/backdoor")).toBeInTheDocument();
    // routine event carries the Expected tag; the other one is marked for review
    expect(screen.getByText("Review")).toBeInTheDocument();
    expect(screen.getAllByText("Expected").length).toBeGreaterThan(0);
  });

  it("asks for the last 24 h of every area by default", async () => {
    renderCard();
    await screen.findByText("/etc/passwd");
    const { url, params } = lastParams();
    expect(url).toBe("/admin/security/malware/audit/watch");
    expect(params.keys).toBeUndefined();
    const ageMs = Date.now() - new Date(params.since as string).getTime();
    expect(ageMs).toBeGreaterThan(23 * 3_600_000);
    expect(ageMs).toBeLessThan(24 * 3_600_000);
  });

  it("changing the area filter changes the query", async () => {
    renderCard();
    await screen.findByText("/etc/passwd");
    fireEvent.mouseDown(screen.getByRole("combobox"));
    fireEvent.click(await screen.findByTitle("Sudo rules"));
    await waitFor(() => expect(lastParams().params.keys).toBe("jabali_privilege"));
  });

  it("changing the range to 7 d widens the window but stays inside the server limit", async () => {
    renderCard();
    await screen.findByText("/etc/passwd");
    fireEvent.click(screen.getByText("7 d"));
    await waitFor(() => {
      const ageMs = Date.now() - new Date(lastParams().params.since as string).getTime();
      expect(ageMs).toBeGreaterThan(6.9 * 24 * 3_600_000);
      expect(ageMs).toBeLessThan(7 * 24 * 3_600_000);
    });
  });

  it("shows an error, not 'no changes', when the query fails", async () => {
    mocked.get.mockRejectedValue(new Error("boom"));
    renderCard();
    expect(await screen.findByText(/Could not read the audit log/)).toBeInTheDocument();
    expect(screen.queryByText("No changes recorded in this range")).not.toBeInTheDocument();
  });

  it("warns when the limit hid older matches", async () => {
    mocked.get.mockResolvedValue({ data: { ...EVENTS, limited: true } });
    renderCard();
    expect(await screen.findByText(/Narrow the area filter/)).toBeInTheDocument();
  });

  it("says when the log was only scanned in part", async () => {
    mocked.get.mockResolvedValue({ data: { ...EVENTS, truncated: true } });
    renderCard();
    expect(await screen.findByText(/too large to scan in full/)).toBeInTheDocument();
  });

  it("does not claim 'no changes' when the log was only read in part and nothing was found", async () => {
    mocked.get.mockResolvedValue({ data: { ...EVENTS, events: [], truncated: true } });
    renderCard();
    expect(
      await screen.findByText("No changes found in the part of the log that could be read"),
    ).toBeInTheDocument();
    expect(screen.queryByText("No changes recorded in this range")).not.toBeInTheDocument();
  });

  it("keeps the normal empty text when the whole log was read", async () => {
    mocked.get.mockResolvedValue({ data: { ...EVENTS, events: [], truncated: false } });
    renderCard();
    expect(await screen.findByText("No changes recorded in this range")).toBeInTheDocument();
  });
});
