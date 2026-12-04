import { describe, expect, it } from "vitest";
import { nextSelection } from "./rowSelect";

const rows = ["a", "b", "c", "d", "e"];

describe("nextSelection (GH #2669 Ctrl/Shift row selection)", () => {
  it("Ctrl-click toggles a row and sets the anchor", () => {
    expect(nextSelection([], rows, null, { key: "b", toggle: true, range: false })).toEqual({ selected: ["b"], anchor: "b" });
    expect(nextSelection(["b", "d"], rows, "b", { key: "d", toggle: true, range: false })).toEqual({ selected: ["b"], anchor: "d" });
  });

  it("Shift-click replaces the selection with anchor..row in shown order, either direction", () => {
    expect(nextSelection(["e"], rows, "b", { key: "d", toggle: false, range: true })).toEqual({ selected: ["b", "c", "d"], anchor: "b" });
    expect(nextSelection([], rows, "d", { key: "a", toggle: false, range: true }).selected).toEqual(["a", "b", "c", "d"]);
  });

  it("Ctrl+Shift adds the range to the selection", () => {
    expect(nextSelection(["e"], rows, "a", { key: "b", toggle: true, range: true }).selected).toEqual(["e", "a", "b"]);
  });

  it("Shift-click with no anchor on screen starts one at the clicked row", () => {
    expect(nextSelection(["e"], rows, null, { key: "c", toggle: false, range: true })).toEqual({ selected: ["c"], anchor: "c" });
    expect(nextSelection(["e"], rows, "gone", { key: "c", toggle: false, range: true })).toEqual({ selected: ["c"], anchor: "c" });
  });

  it("a click with no modifier leaves the selection alone", () => {
    expect(nextSelection(["a"], rows, "a", { key: "c", toggle: false, range: false })).toEqual({ selected: ["a"], anchor: "a" });
  });
});
