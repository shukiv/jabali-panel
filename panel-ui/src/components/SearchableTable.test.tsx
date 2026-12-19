// SearchableTable.test.tsx — onSearchChange fires only for a new search.
//
// Callers reset to page 1 on every onSearchChange. The debounced effect used
// to fire the unchanged initial query 300ms after mount, which undid a page
// click made in that window (seen as a flaky WAF blocks paging test).
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { SearchableTableStringQ } from "./SearchableTable";

const rows = [{ id: 1, name: "one" }];

function renderTable(onSearchChange: (q: string) => void, initialSearch?: string) {
  render(
    <SearchableTableStringQ<{ id: number; name: string }>
      rowKey="id"
      dataSource={rows}
      columns={[{ title: "Name", dataIndex: "name" }]}
      onSearchChange={onSearchChange}
      initialSearch={initialSearch}
      searchPlaceholder="Search…"
    />,
  );
  return screen.getByPlaceholderText("Search…");
}

describe("SearchableTableStringQ onSearchChange", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("does not fire the unchanged initial search on mount", () => {
    const onSearchChange = vi.fn();
    renderTable(onSearchChange, "abc");
    act(() => vi.advanceTimersByTime(1000));
    expect(onSearchChange).not.toHaveBeenCalled();
  });

  it("fires once per new search after the debounce, and not when typed back", () => {
    const onSearchChange = vi.fn();
    const input = renderTable(onSearchChange);
    fireEvent.change(input, { target: { value: "web" } });
    act(() => vi.advanceTimersByTime(299));
    expect(onSearchChange).not.toHaveBeenCalled();
    act(() => vi.advanceTimersByTime(1));
    expect(onSearchChange).toHaveBeenCalledExactlyOnceWith("web");

    fireEvent.change(input, { target: { value: "web " } });
    act(() => vi.advanceTimersByTime(1000));
    expect(onSearchChange).toHaveBeenCalledTimes(1);

    fireEvent.change(input, { target: { value: "" } });
    act(() => vi.advanceTimersByTime(300));
    expect(onSearchChange).toHaveBeenLastCalledWith("");
    expect(onSearchChange).toHaveBeenCalledTimes(2);
  });

  it("still fires right away on Enter, even for the same search", () => {
    const onSearchChange = vi.fn();
    const input = renderTable(onSearchChange, "abc");
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", keyCode: 13 });
    expect(onSearchChange).toHaveBeenCalledExactlyOnceWith("abc");
  });

  it("follows an outside search change without calling the callback", () => {
    const onSearchChange = vi.fn();
    const table = render(
      <SearchableTableStringQ
        rowKey="id"
        dataSource={rows}
        columns={[{ title: "Name", dataIndex: "name" }]}
        onSearchChange={onSearchChange}
        initialSearch=""
        searchPlaceholder="Search…"
      />,
    );

    table.rerender(
      <SearchableTableStringQ
        rowKey="id"
        dataSource={rows}
        columns={[{ title: "Name", dataIndex: "name" }]}
        onSearchChange={onSearchChange}
        initialSearch="blue"
        searchPlaceholder="Search…"
      />,
    );

    expect(screen.getByPlaceholderText("Search…")).toHaveValue("blue");
    expect(onSearchChange).not.toHaveBeenCalled();
  });

  it("cancels a pending typed search when the URL search changes", () => {
    const onSearchChange = vi.fn();
    const table = render(
      <SearchableTableStringQ
        rowKey="id"
        dataSource={rows}
        columns={[{ title: "Name", dataIndex: "name" }]}
        onSearchChange={onSearchChange}
        initialSearch=""
        searchPlaceholder="Search…"
      />,
    );
    fireEvent.change(screen.getByPlaceholderText("Search…"), { target: { value: "re" } });

    table.rerender(
      <SearchableTableStringQ
        rowKey="id"
        dataSource={rows}
        columns={[{ title: "Name", dataIndex: "name" }]}
        onSearchChange={onSearchChange}
        initialSearch="green"
        searchPlaceholder="Search…"
      />,
    );

    expect(screen.getByPlaceholderText("Search…")).toHaveValue("green");
    act(() => vi.advanceTimersByTime(1000));
    expect(onSearchChange).not.toHaveBeenCalled();
  });
});
