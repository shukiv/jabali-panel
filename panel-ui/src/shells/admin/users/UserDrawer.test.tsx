import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router";

const mutateAsync = vi.fn();
vi.mock("../../../hooks/useQueries", () => ({
  useCreateMutation: () => ({ mutateAsync, isPending: false }),
  useOneQuery: () => ({ data: undefined, isLoading: false }),
  useUpdateMutation: () => ({ mutateAsync: vi.fn(), isPending: false }),
}));
vi.mock("../../../hooks/useSelectQuery", () => ({ useSelectQuery: () => ({ options: [], isLoading: false }) }));
vi.mock("../../../lib/feedback", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../lib/feedback")>();
  return {
    ...actual,
    feedback: {
      ...actual.feedback,
      message: { success: vi.fn(), error: vi.fn() },
    },
  };
});

import { UserDrawer } from "./UserDrawer";

describe("UserDrawer provisioning warning", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("keeps the create warning visible with its reason and reprovision link", async () => {
    mutateAsync.mockResolvedValue({ id: "user-1", provision_warning: "useradd failed: account setup failed" });
    render(<MemoryRouter><UserDrawer open onClose={() => {}} /></MemoryRouter>);

    fireEvent.change(screen.getByLabelText("Username"), { target: { value: "alice" } });
    fireEvent.change(screen.getByLabelText("Password"), { target: { value: "password1234" } });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));

    expect(await screen.findByText("The account was saved, but its server account and home folder were not created.")).toBeInTheDocument();
    expect(screen.getByText("useradd failed: account setup failed")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Reprovision user" })).toHaveAttribute("href", "/jabali-admin/users/user-1");
  });
});
