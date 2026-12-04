// GH #2669 follow-up: desktop-style row selection in the file list.
// Ctrl/⌘-click toggles one row and makes it the anchor. Shift-click selects
// the rows from the anchor to the clicked row, in the order shown; with
// Ctrl/⌘ held too, that range is added to the selection instead of
// replacing it. A plain click is not a selection click (it opens folders).

export interface RowClick {
  key: string;
  toggle: boolean; // Ctrl or ⌘ held
  range: boolean; // Shift held
}

export function nextSelection(
  selected: string[],
  ordered: string[],
  anchor: string | null,
  click: RowClick,
): { selected: string[]; anchor: string | null } {
  const { key, toggle, range } = click;
  const a = anchor === null ? -1 : ordered.indexOf(anchor);
  const b = ordered.indexOf(key);
  if (range && a >= 0 && b >= 0) {
    const span = ordered.slice(Math.min(a, b), Math.max(a, b) + 1);
    return { selected: [...new Set([...(toggle ? selected : []), ...span])], anchor };
  }
  if (range) {
    // No anchor on screen yet: this row starts one.
    return { selected: toggle ? [...new Set([...selected, key])] : [key], anchor: key };
  }
  if (toggle) {
    return {
      selected: selected.includes(key) ? selected.filter((k) => k !== key) : [...selected, key],
      anchor: key,
    };
  }
  return { selected, anchor };
}
