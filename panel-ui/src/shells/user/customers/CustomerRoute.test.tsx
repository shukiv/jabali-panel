import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { describe, expect, it, vi } from "vitest";

const { auth, page } = vi.hoisted(() => ({ auth: { canManageCustomers: false }, page: vi.fn(() => <div>customer page</div>) }));
vi.mock("../../../auth/AuthContext", () => ({ useAuth: () => auth }));
vi.mock("./CustomersPage", () => ({ CustomersPage: page }));
import { CustomerRoute } from "./CustomerRoute";

function Where() { return <div data-testid="location">{useLocation().pathname}</div>; }

describe("CustomerRoute", () => {
  it("redirects a non-reseller to the user dashboard", () => {
    auth.canManageCustomers = false;
    render(<MemoryRouter initialEntries={["/jabali-panel/customers"]}><Routes><Route path="/jabali-panel/customers" element={<CustomerRoute />} /><Route path="/jabali-panel/dashboard" element={<Where />} /></Routes></MemoryRouter>);
    expect(screen.getByTestId("location")).toHaveTextContent("/jabali-panel/dashboard");
  });
});
