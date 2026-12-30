// GH #3007: select mailboxes, set one quota; one PATCH per mailbox, in order,
// a failure shown with its address and detail while the rest still change.
import { App, Table } from "antd";
import { AxiosError } from "axios";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";

import { MAILBOX_BULK_QUOTA_MAX, useMailboxBulkQuota } from "./MailboxBulkQuota";
import type { Mailbox } from "../../hooks/useMailboxes";

vi.mock("../../apiClient", () => ({ apiClient: { patch: vi.fn() } }));
vi.mock("../../lib/feedback", () => ({
  feedback: { message: { success: vi.fn(), error: vi.fn(), warning: vi.fn(), info: vi.fn() } },
}));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (k: string, o?: Record<string, unknown>) => (o && "changed" in o ? `${k} ${o.changed}/${o.failed}` : k),
  }),
}));

import { apiClient } from "../../apiClient";
import { feedback } from "../../lib/feedback";

const patch = apiClient.patch as unknown as ReturnType<typeof vi.fn>;
const MIB = 1024 * 1024;

const mbx = (n: number) => ({ id: `m${n}`, email: `u${n}@example.com`, domain_id: "d1" }) as Mailbox;
const ROWS = [1, 2, 3, 4].map(mbx);

function Harness({ resetKey = "p1" }: { resetKey?: string }) {
  const bulk = useMailboxBulkQuota(resetKey);
  return (
    <>
      {bulk.bar}
      <Table<Mailbox>
        rowKey="id"
        dataSource={ROWS}
        pagination={false}
        rowSelection={bulk.rowSelection}
        columns={[{ title: "Email", dataIndex: "email" }]}
      />
    </>
  );
}

const wrap = (resetKey: string) => (
  <QueryClientProvider client={new QueryClient()}>
    <App>
      <Harness resetKey={resetKey} />
    </App>
  </QueryClientProvider>
);

const tick = (email: string) =>
  fireEvent.click(within(screen.getByText(email).closest("tr") as HTMLElement).getByRole("checkbox"));

beforeEach(() => {
  patch.mockReset();
  patch.mockResolvedValue({ data: {} });
});

describe("mailbox bulk set quota", () => {
  it("hides the action with nothing selected", () => {
    render(wrap("p1"));
    expect(screen.queryByText(/mailboxbulkquota.set_quota/)).toBeNull();
  });

  it("sends one PATCH per selected mailbox, in order, with that quota", async () => {
    render(wrap("p1"));
    tick("u1@example.com");
    tick("u2@example.com");
    tick("u3@example.com");
    fireEvent.click(screen.getByRole("button", { name: /mailboxbulkquota.set_quota \(3\)/ }));
    const input = await screen.findByRole("spinbutton", { name: "mailboxbulkquota.quota_mib" });
    fireEvent.change(input, { target: { value: "2048" } });
    fireEvent.click(screen.getByRole("button", { name: "mailboxbulkquota.apply" }));
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(3));
    expect(patch.mock.calls).toEqual([
      ["/mailboxes/m1", { quota_bytes: 2048 * MIB }],
      ["/mailboxes/m2", { quota_bytes: 2048 * MIB }],
      ["/mailboxes/m3", { quota_bytes: 2048 * MIB }],
    ]);
    expect(await screen.findByText("mailboxbulkquota.summary 3/0")).toBeInTheDocument();
  });

  it("lists a failing mailbox with its detail and still changes the others", async () => {
    patch.mockImplementation((url: string) =>
      url === "/mailboxes/m2"
        ? Promise.reject(
            new AxiosError("x", "ERR_BAD_REQUEST", undefined, undefined, {
              status: 422,
              statusText: "",
              headers: {},
              config: {} as never,
              data: { detail: "quota is over the package cap" },
            }),
          )
        : Promise.resolve({ data: {} }),
    );
    render(wrap("p1"));
    tick("u1@example.com");
    tick("u2@example.com");
    tick("u3@example.com");
    fireEvent.click(screen.getByRole("button", { name: /mailboxbulkquota.set_quota/ }));
    fireEvent.click(await screen.findByRole("button", { name: "mailboxbulkquota.apply" }));
    expect(await screen.findByText("mailboxbulkquota.summary 2/1")).toBeInTheDocument();
    expect(patch).toHaveBeenCalledTimes(3);
    const item = within(screen.getByRole("dialog")).getByText("u2@example.com").closest("li") as HTMLElement;
    expect(item).toHaveTextContent("quota is over the package cap");
  });

  it("drops the selection when the view key changes", () => {
    const { rerender } = render(wrap("p1"));
    tick("u1@example.com");
    expect(screen.getByRole("button", { name: /set_quota \(1\)/ })).toBeInTheDocument();
    rerender(wrap("p2"));
    expect(screen.queryByText(/mailboxbulkquota.set_quota/)).toBeNull();
  });

  it("caps the selection at the maximum", () => {
    const qc = new QueryClient();
    const w = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useMailboxBulkQuota("k"), { wrapper: w });
    const rows = Array.from({ length: MAILBOX_BULK_QUOTA_MAX + 1 }, (_, i) => mbx(i));
    act(() => result.current.rowSelection.onChange?.(rows.map((r) => r.id), rows, { type: "all" }));
    expect(result.current.rowSelection.selectedRowKeys).toHaveLength(MAILBOX_BULK_QUOTA_MAX);
    expect(feedback.message.warning).toHaveBeenCalled();
  });
});
