// DatabaseChownAction.test.tsx — the chown response carries the moved DB
// users' new passwords; each is shown once in the reveal-once modal, and the
// action only ends after the last one is closed.
import { App } from "antd";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { DatabaseChownAction } from "./DatabaseChownAction";

const post = vi.fn();

// jsdom does not render AntD's virtual option list; a native select keeps the
// owner pick simple and leaves the rest of the modal real.
vi.mock("antd", async (orig) => {
  const actual = await orig<typeof import("antd")>();
  return {
    ...actual,
    Select: ({ options, onChange }: { options: { value: string; label: string }[]; onChange: (v: string) => void }) => (
      <select aria-label="owner" onChange={(e) => onChange(e.target.value)} defaultValue="">
        <option value="" />
        {options.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </select>
    ),
  };
});

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (k: string) => k }),
}));
vi.mock("../../../apiClient", () => ({ apiClient: { post: (...a: unknown[]) => post(...a) } }));
vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));
vi.mock("../../../lib/feedback", () => ({
  feedback: { message: { success: vi.fn(), error: vi.fn() } },
}));
vi.mock("../../../hooks/useQueries", () => ({
  useListQuery: () => ({
    isLoading: false,
    items: [{ id: "bob", username: "bob", is_admin: false, linux_uid: 1002 }],
  }),
}));

const database = { id: "db1", user_id: "alice", name: "alice_blog", engine: "mariadb" };

function renderAction(onClose: () => void) {
  return render(
    <App>
      <DatabaseChownAction database={database as never} open onClose={onClose} />
    </App>,
  );
}

async function submit() {
  fireEvent.change(screen.getByLabelText("owner"), { target: { value: "bob" } });
  fireEvent.click(screen.getByRole("button", { name: /change owner/i }));
}

describe("DatabaseChownAction new passwords", () => {
  beforeEach(() => post.mockReset());

  it("shows each rotated password once and ends after the last", async () => {
    post.mockResolvedValue({
      data: {
        id: "db1",
        user_id: "bob",
        name: "bob_blog",
        renamed_users: ["bob_web", "bob_ro"],
        rotated_passwords: [
          { db_user_name: "bob_web", password: "pw-one" },
          { db_user_name: "bob_ro", password: "pw-two" },
        ],
      },
    });
    const onClose = vi.fn();
    renderAction(onClose);
    await submit();

    expect(await screen.findByText("bob_web")).toBeTruthy();
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: /i have saved the password/i }));

    expect(await screen.findByText("bob_ro")).toBeTruthy();
    expect(screen.queryByText("bob_web")).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: /i have saved the password/i }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("closes at once when no password came back", async () => {
    post.mockResolvedValue({ data: { id: "db1", rotated_passwords: [] } });
    const onClose = vi.fn();
    renderAction(onClose);
    await submit();
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });
});
