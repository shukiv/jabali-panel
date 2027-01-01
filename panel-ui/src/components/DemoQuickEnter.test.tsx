import { render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";

import type { ServiceInfoDemo } from "../useServiceInfo";
import { DemoQuickEnter } from "./DemoQuickEnter";

let demo: ServiceInfoDemo | undefined;
vi.mock("../useServiceInfo", () => ({
  useServiceInfo: () => ({ data: { demo } }),
}));

it("shows the GitHub star link alongside both demo sign-in buttons", () => {
  demo = {
    enabled: true,
    admin_email: "admin@example.test",
    admin_password: "demo-placeholder",
    user_email: "user@example.test",
    user_password: "demo-placeholder",
  };
  render(<DemoQuickEnter onEnter={vi.fn()} />);
  expect(screen.getByRole("button", { name: "Enter as admin" })).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Enter as user" })).toBeInTheDocument();
  const link = screen.getByRole("link", { name: "⭐ Star on GitHub" });
  expect(link).toHaveAttribute("href", "https://github.com/shukiv/jabali-panel");
  expect(link).toHaveAttribute("target", "_blank");
  expect(link).toHaveAttribute("rel", "noopener noreferrer");
});

it.each([undefined, { enabled: false }, { enabled: true }])(
  "renders nothing without a usable demo account (%j)",
  (info) => {
    demo = info;
    const { container } = render(<DemoQuickEnter onEnter={vi.fn()} />);
    expect(container).toBeEmptyDOMElement();
  },
);
