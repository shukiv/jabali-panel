// A loading antd Table must not show its empty state (text + CTA) under the
// spinner. global.css hides the placeholder while the Spin is spinning; these
// tests pin the class names that rule relies on, so an antd upgrade that
// renames them fails here instead of bringing the flash back.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { render } from "@testing-library/react";
import { Table } from "antd";
import { describe, expect, it } from "vitest";

const SELECTOR = ".ant-spin-spinning .ant-table-placeholder > td";
const columns = [{ title: "Name", dataIndex: "name" }];

describe("table empty state while loading", () => {
  it("renders the placeholder inside a spinning Spin while loading", () => {
    const { container } = render(<Table loading dataSource={[]} columns={columns} locale={{ emptyText: "EMPTY" }} />);
    expect(container.querySelector(SELECTOR)).not.toBeNull();
  });

  it("has no spinning Spin once loaded, so a real empty state stays visible", () => {
    const { container } = render(<Table dataSource={[]} columns={columns} locale={{ emptyText: "EMPTY" }} />);
    expect(container.querySelector(".ant-spin-spinning")).toBeNull();
    expect(container.querySelector(".ant-table-placeholder")).not.toBeNull();
  });

  it("global.css hides the placeholder content while spinning", () => {
    const css = readFileSync(resolve(__dirname, "../global.css"), "utf8");
    expect(css).toContain(SELECTOR);
  });
});
