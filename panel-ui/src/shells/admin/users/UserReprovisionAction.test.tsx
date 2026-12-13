import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const invalidateQueries = vi.fn();
vi.mock("@tanstack/react-query", () => ({ useQueryClient: () => ({ invalidateQueries }) }));
vi.mock("../../../apiClient", () => ({ apiClient: { post: vi.fn() } }));
vi.mock("../../../lib/feedback", () => ({ feedback: { message: { success: vi.fn(), error: vi.fn() } } }));

import { apiClient } from "../../../apiClient";
import { feedback } from "../../../lib/feedback";
import { UserReprovisionAction } from "./UserReprovisionAction";

const mockPost = apiClient.post as ReturnType<typeof vi.fn>;
const mockError = feedback.message.error as ReturnType<typeof vi.fn>;

describe("UserReprovisionAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("posts the password and refreshes the user after success", async () => {
    mockPost.mockResolvedValue({ data: {} });
    render(<UserReprovisionAction userId="u1" userLabel="alice" />);
    fireEvent.click(screen.getByRole("button", { name: "Reprovision" }));
    fireEvent.change(screen.getByLabelText("New password"), { target: { value: "password1234" } });
    fireEvent.click(screen.getAllByRole("button", { name: "Reprovision" })[1]);

    await waitFor(() => expect(mockPost).toHaveBeenCalledWith("/users/u1/reprovision", { password: "password1234" }));
    await waitFor(() => expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ["admin-user", "u1"] }));
  });

  it.each([
    [409, "A server account with this name already exists and was not created by the panel. Choose a different username."],
    [502, "The server's host agent failed — details are in the server logs."],
  ])("shows the API error from HTTP %i", async (_status, message) => {
    mockPost.mockRejectedValue(new Error(message));
    render(<UserReprovisionAction userId="u1" userLabel="alice" />);
    fireEvent.click(screen.getByRole("button", { name: "Reprovision" }));
    fireEvent.change(screen.getByLabelText("New password"), { target: { value: "password1234" } });
    fireEvent.click(screen.getAllByRole("button", { name: "Reprovision" })[1]);

    expect(await screen.findByText(/Reprovision alice/)).toBeInTheDocument();
    expect(mockError).toHaveBeenCalledWith(message);
  });
});
