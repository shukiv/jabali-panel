// FileManagerPage.selection.test.tsx — GH #2669 follow-up. Ctrl/⌘-click and
// Shift-click select rows like a desktop file manager, a modifier click on a
// folder's name selects it instead of opening it, and a dragged row can be
// dropped on a folder in the tree (which lights up while it is over it).
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (k: string) => k }),
}));

import { FileManagerPage } from "./FileManagerPage";
import type { FilesApi } from "./filesApi";

const entry = (name: string, is_dir = false) => ({
  name,
  is_dir,
  size: 1,
  mode: is_dir ? "drwxr-xr-x" : "-rw-r--r--",
  mod_time: "2026-12-01T00:00:00Z",
  is_symlink: false,
  has_subdirs: false,
});

const dragMime = "application/x-jabali-file-path";

function setup() {
  const api = {
    list: vi.fn(async () => ({ path: "/r", entries: [entry("box", true), entry("a.txt"), entry("b.txt"), entry("c.txt")] })),
    tree: vi.fn(async () => ({ path: "/r", entries: [entry("box", true)] })),
    move: vi.fn(async () => undefined),
  } as unknown as FilesApi;
  const view = render(
    <MemoryRouter>
      <FileManagerPage api={api} rootPath="/r" />
    </MemoryRouter>,
  );
  const row = (name: string) => view.container.querySelector(`tr[data-row-key="${name}"]`) as HTMLElement;
  const checked = () =>
    Array.from(view.container.querySelectorAll<HTMLElement>("tr[data-row-key]"))
      .filter((tr) => (tr.querySelector("input[type=checkbox]") as HTMLInputElement | null)?.checked)
      .map((tr) => tr.dataset.rowKey);
  return { api, row, checked };
}

function dragData(paths: string[]) {
  return { types: [dragMime], getData: (t: string) => (t === dragMime ? JSON.stringify(paths) : ""), dropEffect: "" };
}

describe("FileManagerPage row selection (GH #2669)", () => {
  it("Ctrl-click toggles, Shift-click selects the range, a plain click selects nothing", async () => {
    const { row, checked } = setup();
    await waitFor(() => expect(row("c.txt")).toBeTruthy());

    fireEvent.click(row("a.txt"));
    expect(checked()).toEqual([]);

    fireEvent.click(row("a.txt"), { ctrlKey: true });
    expect(checked()).toEqual(["a.txt"]);

    fireEvent.click(row("c.txt"), { shiftKey: true });
    expect(checked()).toEqual(["a.txt", "b.txt", "c.txt"]);

    fireEvent.click(row("b.txt"), { metaKey: true });
    expect(checked()).toEqual(["a.txt", "c.txt"]);
  });

  it("a Ctrl-click on a folder's name selects it instead of opening it", async () => {
    const { api, row, checked } = setup();
    await waitFor(() => expect(row("box")).toBeTruthy());
    fireEvent.click(row("box").querySelector(".ant-space") as HTMLElement, { ctrlKey: true });
    expect(checked()).toEqual(["box"]);
    expect(api.list).toHaveBeenCalledTimes(1);
  });

  it("moves dragged rows onto a folder in the tree, highlighting it while over it", async () => {
    const { api, row } = setup();
    await waitFor(() => expect(row("a.txt")).toBeTruthy());
    const treeBox = (await screen.findAllByText("box")).map((el) => el.closest("span[style], .ant-tree span")).find(
      (el) => el?.closest(".ant-tree"),
    ) as HTMLElement;
    expect(treeBox).toBeTruthy();

    fireEvent.dragOver(treeBox, { dataTransfer: dragData(["/r/a.txt", "/r/b.txt"]) });
    expect(treeBox.getAttribute("style") ?? "").toContain("dashed");

    fireEvent.drop(treeBox, { dataTransfer: dragData(["/r/a.txt", "/r/b.txt"]) });
    await waitFor(() => expect(api.move).toHaveBeenCalledTimes(2));
    expect(api.move).toHaveBeenCalledWith("/r/a.txt", "/r/box");
    expect(api.move).toHaveBeenCalledWith("/r/b.txt", "/r/box");
    expect(treeBox.getAttribute("style") ?? "").not.toContain("dashed");
  });
});
