import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { describe, expect, it, vi } from "vitest";

const { auth, page } = vi.hoisted(() => ({
  auth: { canManageCustomers: false, isLoading: false },
  page: vi.fn(() => <div>customer page</div>),
}));
vi.mock("../../../auth/AuthContext", () => ({ useAuth: () => auth }));
vi.mock("./CustomersPage", () => ({ CustomersPage: page }));
import { CustomerRoute } from "./CustomerRoute";

function Where() {
  return <div data-testid="location">{useLocation().pathname}</div>;
}

function mountRoute() {
  return render(
    <MemoryRouter initialEntries={["/jabali-panel/customers"]}>
      <Routes>
        <Route path="/jabali-panel/customers" element={<CustomerRoute />} />
        <Route path="/jabali-panel/dashboard" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("CustomerRoute", () => {
  it("waits for /me before deciding whether to redirect", () => {
    auth.canManageCustomers = false;
    auth.isLoading = true;
    mountRoute();
    expect(screen.queryByTestId("location")).not.toBeInTheDocument();
    expect(screen.queryByText("customer page")).not.toBeInTheDocument();
  });

  it("redirects a loaded non-reseller to the user dashboard", () => {
    auth.canManageCustomers = false;
    auth.isLoading = false;
    mountRoute();
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/jabali-panel/dashboard",
    );
  });

  it("renders the page for a reseller", () => {
    auth.canManageCustomers = true;
    auth.isLoading = false;
    mountRoute();
    expect(screen.getByText("customer page")).toBeInTheDocument();
  });
});
