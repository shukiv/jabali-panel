import { describe, expect, it } from "vitest";
import { mapTargetOptions } from "./mapTargetOptions";

describe("mapTargetOptions", () => {
  it("leaves administrator accounts out", () => {
    const opts = mapTargetOptions([
      { id: "U1", username: "acme" },
      { id: "A1", username: "root-admin", is_admin: true },
    ]);
    expect(opts.map((o) => o.value)).toEqual(["", "U1"]);
  });
});
