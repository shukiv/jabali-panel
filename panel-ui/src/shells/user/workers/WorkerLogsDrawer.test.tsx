// The log is the worker's own output: it must reach the page as text only.
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", async () => {
  const kit = await import("./testkit");
  return { apiClient: kit.api };
});

import { WorkerLogsDrawer } from "./WorkerLogsDrawer";
import { api, renderWithClient, worker } from "./testkit";

beforeEach(() => {
  for (const f of Object.values(api)) f.mockReset();
});

describe("WorkerLogsDrawer", () => {
  it("renders a log line holding markup as text, creating no element", async () => {
    api.get.mockResolvedValue({ data: { log: "started\n<script>alert(1)</script>\n<img src=x onerror=alert(2)>" } });
    renderWithClient(<WorkerLogsDrawer worker={worker()} onClose={() => {}} />);
    await waitFor(() => expect(document.querySelector("pre")?.textContent).toContain("<script>alert(1)</script>"));
    const pre = document.querySelector("pre") as HTMLPreElement;
    expect(pre.textContent).toContain("<img src=x onerror=alert(2)>");
    expect(pre.querySelector("*")).toBeNull();
    expect(document.querySelector("script")).toBeNull();
    expect(document.querySelector("img[src='x']")).toBeNull();
    expect(api.get.mock.calls[0][0]).toBe("/workers/w1/logs?lines=200");
  });

  it("refetches on Refresh and says when the log was fetched", async () => {
    api.get.mockResolvedValue({ data: { log: "one" } });
    renderWithClient(<WorkerLogsDrawer worker={worker()} onClose={() => {}} />);
    await screen.findByText(/Fetched at/);
    fireEvent.click(screen.getByRole("button", { name: /Refresh/ }));
    await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
  });
});
