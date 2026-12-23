import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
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
    // Getters, not a spread: a spread freezes the static Modal before
    // FeedbackBridge binds the per-test App instance. The static Modal renders
    // into a root nothing unmounts, and its scheduler work outlives jsdom.
    feedback: {
      get modal() {
        return actual.feedback.modal;
      },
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
    const onClose = vi.fn();
    const { unmount } = render(<MemoryRouter><UserDrawer open onClose={onClose} /></MemoryRouter>);

    fireEvent.change(screen.getByLabelText("Username"), { target: { value: "alice" } });
    fireEvent.change(screen.getByLabelText("Password"), { target: { value: "password1234" } });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));

    expect(await screen.findByText("The account was saved, but its server account and home folder were not created.")).toBeInTheDocument();
    expect(screen.getByText("useradd failed: account setup failed")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Reprovision user" })).toHaveAttribute("href", "/jabali-admin/users/user-1");

    // The warning is rendered before handleFinish reaches its final onClose.
    // Wait for that continuation before tearing down the test environment.
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    await act(async () => {
      unmount();
    });
  });
});
