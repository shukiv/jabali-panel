// BackupSchedulesCard.access.test.tsx
//
// "New schedule" is offered only to an account that may schedule backups. The
// API answers 403 to an account without a hosting package, and the card then
// says backups are not in the plan; any other failure offers a Retry.
import { App } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (k: string) => k }),
}));

vi.mock("../../apiClient", () => ({
  apiClient: { get: vi.fn(), put: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

import { apiClient } from "../../apiClient";
import { BackupSchedulesCard } from "./BackupSchedulesCard";

const mocked = apiClient as unknown as { get: ReturnType<typeof vi.fn> };

const NOT_INCLUDED = "myprofileschedulecard.scheduled_backups_are_not_included_in_your_h";
const LOAD_ERROR = "backupschedulescard.load_error";

const VIEW = {
  schedules: [] as unknown[],
  max_backup_schedules: 1,
  max_backups: 7,
  scheduled_backups_enabled: true,
  multi_enabled: true,
  window_start: "02:00",
  window_end: "05:00",
};
const ROW = { id: "s1", enabled: true, content: "full", cadence: "daily" };

let listSchedules: () => Promise<unknown>;
const answer = (view: typeof VIEW) => async () => ({ data: { data: view } });
const fail = (status: number, error: string) => async () => {
  throw { response: { status, data: { status: "error", error } } };
};

beforeEach(() => {
  vi.clearAllMocks();
  mocked.get.mockImplementation(async (url: string) => {
    if (url === "/me/backup-schedules") return listSchedules();
    if (url === "/me/backups/destinations") return { data: { data: [], allow_local: false } };
    throw new Error(`unexpected GET ${url}`);
  });
});

function renderCard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <App>
        <BackupSchedulesCard />
      </App>
    </QueryClientProvider>,
  );
}

const newButton = () => screen.queryByRole("button", { name: /New schedule/ }) as HTMLButtonElement | null;
const listCalls = () => mocked.get.mock.calls.filter(([url]) => url === "/me/backup-schedules").length;

describe("BackupSchedulesCard, who may add a schedule", () => {
  it("has no New schedule while the list is loading", async () => {
    let loaded!: (res: unknown) => void;
    listSchedules = () => new Promise((resolve) => (loaded = resolve));
    renderCard();
    expect(screen.getByText("Backup schedules")).toBeTruthy();
    expect(listCalls()).toBe(1);
    expect(newButton()).toBeNull();

    loaded({ data: { data: VIEW } });
    expect(await screen.findByText("0 / 1")).toBeTruthy();
    expect(newButton()).not.toBeNull();
  });

  it("says backups are not included, without New schedule, when the API answers 403", async () => {
    listSchedules = fail(403, "backups_not_included");
    renderCard();
    expect(await screen.findByText(NOT_INCLUDED)).toBeTruthy();
    expect(newButton()).toBeNull();
    expect(screen.queryByText(LOAD_ERROR)).toBeNull();
  });

  it("offers Retry, without New schedule, when the list fails to load", async () => {
    listSchedules = fail(500, "internal");
    renderCard();
    expect(await screen.findByText(LOAD_ERROR)).toBeTruthy();
    expect(newButton()).toBeNull();
    expect(screen.queryByText(NOT_INCLUDED)).toBeNull();
    expect(listCalls()).toBe(1);

    listSchedules = answer(VIEW);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("0 / 1")).toBeTruthy();
    expect(listCalls()).toBe(2);
    expect(screen.queryByText(LOAD_ERROR)).toBeNull();
    expect(newButton()).not.toBeNull();
  });

  it("has no New schedule when the plan does not include scheduled backups", async () => {
    listSchedules = answer({ ...VIEW, scheduled_backups_enabled: false });
    renderCard();
    expect(await screen.findByText(NOT_INCLUDED)).toBeTruthy();
    expect(newButton()).toBeNull();
  });

  it("enables New schedule below the plan's limit", async () => {
    listSchedules = answer({ ...VIEW, max_backup_schedules: 2, schedules: [ROW] });
    renderCard();
    expect(await screen.findByText("1 / 2")).toBeTruthy();
    expect(newButton()?.disabled).toBe(false);
  });

  it("disables New schedule at the plan's limit", async () => {
    listSchedules = answer({ ...VIEW, schedules: [ROW] });
    renderCard();
    expect(await screen.findByText("1 / 1")).toBeTruthy();
    expect(newButton()?.disabled).toBe(true);
  });
});
