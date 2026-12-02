// FileManagerPage.tree.test.tsx — GH #2669. A folder created in the file
// manager must show in the folder tree (which the Move dialog shares) without
// reloading the page, and a tree refresh must not collapse an open branch.
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (k: string) => k }),
}));

import { FileManagerPage, updateTreeNode, type TreeNode } from "./FileManagerPage";
import type { FilesApi } from "./filesApi";

const dir = (name: string) => ({
  name,
  is_dir: true,
  size: 0,
  mode: "drwxr-xr-x",
  mod_time: "2026-12-01T00:00:00Z",
  is_symlink: false,
  has_subdirs: false,
});

describe("FileManagerPage folder tree (GH #2669)", () => {
  it("shows a new folder in the tree without a page reload", async () => {
    const folders = ["alpha"];
    const api = {
      list: vi.fn(async () => ({ path: "/r", entries: [] })),
      tree: vi.fn(async () => ({ path: "/r", entries: folders.map(dir) })),
      mkdir: vi.fn(async (p: string) => {
        folders.push(p.slice(p.lastIndexOf("/") + 1));
      }),
    } as unknown as FilesApi;

    render(
      <MemoryRouter>
        <FileManagerPage api={api} rootPath="/r" />
      </MemoryRouter>,
    );
    expect(await screen.findByText("alpha")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /New/ }));
    fireEvent.click(await screen.findByText("New Folder"));
    fireEvent.change(await screen.findByPlaceholderText("folder-name"), { target: { value: "beta" } });
    fireEvent.click(screen.getByRole("button", { name: "filemanagerpage.create" }));

    await waitFor(() => expect(api.mkdir).toHaveBeenCalledWith("/r/beta"));
    expect(await screen.findByText("beta")).toBeTruthy();
  });
});

describe("updateTreeNode (GH #2669)", () => {
  const node = (path: string, extra: Partial<TreeNode> = {}): TreeNode => ({
    key: path,
    title: path.slice(path.lastIndexOf("/") + 1),
    path,
    isLeaf: false,
    ...extra,
  });

  it("drops a removed folder, adds a new one, and keeps an open branch", () => {
    const prev = [
      node("/r", {
        children: [node("/r/a", { children: [node("/r/a/a1")] }), node("/r/b")],
      }),
    ];
    const next = updateTreeNode(prev, "/r", [node("/r/a"), node("/r/c")]);
    const kids = next[0].children as TreeNode[];
    expect(kids.map((k) => k.path)).toEqual(["/r/a", "/r/c"]);
    expect((kids[0].children as TreeNode[]).map((k) => k.path)).toEqual(["/r/a/a1"]);
    expect(kids[1].children).toBeUndefined();
  });

  it("drops the loaded subfolders of a folder that has none any more", () => {
    const prev = [node("/r", { children: [node("/r/a", { children: [node("/r/a/a1")] })] })];
    const next = updateTreeNode(prev, "/r", [node("/r/a", { isLeaf: true })]);
    expect((next[0].children as TreeNode[])[0].children).toBeUndefined();
  });
});
