// GH #2982: the Block Country save waits for a slow CrowdSec reload (the server
// allows 120s; axios defaults to 60s), and a failed save re-reads the server
// state instead of keeping the value the form holds.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { useUpdateAppSecGeoblock } from "./useSecurityCrowdsec";

vi.mock("../apiClient", () => ({
  apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() },
}));

import { apiClient } from "../apiClient";

const mocked = apiClient as unknown as { put: ReturnType<typeof vi.fn> };
const KEY = ["security", "crowdsec", "appsec", "geoblock"];

function setup() {
  const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  qc.setQueryData(KEY, { mode: "off", countries: [] });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  );
  return { qc, ...renderHook(() => useUpdateAppSecGeoblock(), { wrapper }) };
}

beforeEach(() => {
  mocked.put.mockReset();
});

describe("useUpdateAppSecGeoblock", () => {
  it("sends a 130s timeout", async () => {
    mocked.put.mockResolvedValue({ data: { mode: "allow", countries: ["IL"] } });
    const { result } = setup();
    await act(async () => {
      await result.current.mutateAsync({ mode: "allow", countries: ["IL"] });
    });
    expect(mocked.put).toHaveBeenCalledWith(
      "/admin/security/crowdsec/appsec/geoblock",
      { mode: "allow", countries: ["IL"] },
      expect.objectContaining({ timeout: 130000 }),
    );
  });

  it("invalidates the geoblock query when the save fails", async () => {
    mocked.put.mockImplementation(async () => {
      throw new Error("crowdsec reload failed, nothing applied");
    });
    const { qc, result } = setup();
    act(() => {
      result.current.mutate({ mode: "allow", countries: ["IL"] });
    });
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(qc.getQueryState(KEY)?.isInvalidated).toBe(true);
  });
});
