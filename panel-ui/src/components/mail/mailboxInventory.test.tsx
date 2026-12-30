// mailboxInventory.test.tsx — the Mailbox Inventory module's invariants
// (JAB-333 / JAB-354). All three mailbox inventories (admin, tenant,
// per-domain) route their webmail launch through useMailboxWebmail, so the
// opener-severing security invariant lives in exactly one tested place.

import {
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../apiClient", () => ({
  apiClient: { post: vi.fn() },
}));
vi.mock("../../lib/feedback", () => ({
  feedback: { message: { warning: vi.fn(), error: vi.fn(), success: vi.fn() } },
}));

import { apiClient } from "../../apiClient";
import { feedback } from "../../lib/feedback";
import {
  formatMailboxBytes,
  MailboxChangePasswordModal,
  MailboxPasswordRevealModal,
  useMailboxPasswordReset,
  useMailboxWebmail,
} from "./mailboxInventory";

const post = apiClient.post as unknown as ReturnType<typeof vi.fn>;
const warn = feedback.message.warning as unknown as ReturnType<typeof vi.fn>;
const err = feedback.message.error as unknown as ReturnType<typeof vi.fn>;
const success = feedback.message.success as unknown as ReturnType<typeof vi.fn>;

function makeWrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  );
  return { wrapper };
}

// A fake popup whose opener starts non-null so we can prove it gets severed.
function fakePopup() {
  return { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
}

beforeEach(() => {
  post.mockReset();
  warn.mockReset();
  err.mockReset();
});

describe("useMailboxWebmail", () => {
  it("severs popup.opener SYNCHRONOUSLY, before the async mint resolves", async () => {
    const popup = fakePopup();
    const openSpy = vi.spyOn(window, "open").mockReturnValue(popup as unknown as Window);
    // Mint that never settles during the synchronous window we assert on.
    post.mockReturnValue(new Promise(() => {}));

    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxWebmail(), { wrapper });

    act(() => result.current.launch("mb-1"));

    // The opener MUST already be null right after launch returns — i.e. before
    // any mint response could navigate the tab (reverse-tabnab guard, JAB-330).
    expect(popup.opener).toBeNull();
    openSpy.mockRestore();
  });

  it("navigates the popup to the minted URL on success", async () => {
    const popup = fakePopup();
    const openSpy = vi.spyOn(window, "open").mockReturnValue(popup as unknown as Window);
    post.mockResolvedValue({ data: { url: "https://webmail.example/sso?t=abc" } });

    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxWebmail(), { wrapper });
    act(() => result.current.launch("mb-1"));

    await waitFor(() =>
      expect(popup.location.href).toBe("https://webmail.example/sso?t=abc"),
    );
    expect(post).toHaveBeenCalledWith("/mailboxes/mb-1/sso");
    openSpy.mockRestore();
  });

  it("closes the popup and says so when the minted link is not a web address", async () => {
    const popup = fakePopup();
    const openSpy = vi.spyOn(window, "open").mockReturnValue(popup as unknown as Window);
    post.mockResolvedValue({ data: { url: "javascript:alert(document.cookie)" } });

    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxWebmail(), { wrapper });
    act(() => result.current.launch("mb-1"));

    await waitFor(() => expect(popup.close).toHaveBeenCalled());
    expect(popup.location.href).toBe("");
    expect(feedback.message.error).toHaveBeenCalledWith("Could not open webmail");
    openSpy.mockRestore();
  });

  it("does NOT mint when the popup is blocked (would burn a one-shot URL)", () => {
    const openSpy = vi.spyOn(window, "open").mockReturnValue(null);

    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxWebmail(), { wrapper });
    act(() => result.current.launch("mb-1"));

    expect(post).not.toHaveBeenCalled();
    expect(warn).toHaveBeenCalledTimes(1);
    openSpy.mockRestore();
  });

  it("surfaces the typed rotate-password hint and closes the popup on mint failure", async () => {
    const popup = fakePopup();
    const openSpy = vi.spyOn(window, "open").mockReturnValue(popup as unknown as Window);
    post.mockRejectedValue({
      response: {
        data: {
          error: "sso_unavailable_rotate_password",
          detail: "Rotate the password to enable SSO.",
        },
      },
    });

    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxWebmail(), { wrapper });
    act(() => result.current.launch("mb-1"));

    await waitFor(() => expect(popup.close).toHaveBeenCalled());
    expect(warn).toHaveBeenCalledWith("Rotate the password to enable SSO.");
    expect(err).not.toHaveBeenCalled();
    openSpy.mockRestore();
  });

  it("surfaces detail on a generic mint failure", async () => {
    const popup = fakePopup();
    const openSpy = vi.spyOn(window, "open").mockReturnValue(popup as unknown as Window);
    post.mockRejectedValue({ response: { data: { detail: "boom" } } });

    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxWebmail(), { wrapper });
    act(() => result.current.launch("mb-1"));

    await waitFor(() => expect(err).toHaveBeenCalledWith("boom"));
    openSpy.mockRestore();
  });
});

describe("useMailboxPasswordReset", () => {
  beforeEach(() => success.mockReset());

  it("reveals a SERVER-GENERATED password exactly once (no toast)", async () => {
    // No custom password → server returns one to reveal.
    post.mockResolvedValue({ data: { password: "GEN-pw-123" } });
    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxPasswordReset(), { wrapper });

    let ok: boolean | undefined;
    await act(async () => {
      ok = await result.current.rotate({ id: "mb-1", email: "a@ex.com", title: "T" });
    });

    expect(ok).toBe(true);
    expect(result.current.reveal).toEqual({ email: "a@ex.com", password: "GEN-pw-123", title: "T" });
    // A revealed one-shot password must NOT also fire a toast (it would imply
    // the caller can ignore the modal).
    expect(success).not.toHaveBeenCalled();
    expect(post).toHaveBeenCalledWith("/mailboxes/mb-1/rotate-password", { new_password: "" });
  });

  it("does NOT reveal when a custom password was accepted (toast only)", async () => {
    post.mockResolvedValue({ data: {} }); // custom pw → nothing to reveal
    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxPasswordReset(), { wrapper });

    await act(async () => {
      await result.current.rotate({ id: "mb-1", email: "a@ex.com", newPassword: "hunter2" });
    });

    expect(result.current.reveal).toBeNull();
    expect(success).toHaveBeenCalledTimes(1);
    expect(post).toHaveBeenCalledWith("/mailboxes/mb-1/rotate-password", { new_password: "hunter2" });
  });

  it("surfaces the server error and returns false on failure (no reveal)", async () => {
    post.mockRejectedValue({ response: { data: { error: "rate limited" } } });
    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxPasswordReset(), { wrapper });

    let ok: boolean | undefined;
    await act(async () => {
      ok = await result.current.rotate({ id: "mb-1", email: "a@ex.com" });
    });

    expect(ok).toBe(false);
    expect(result.current.reveal).toBeNull();
    expect(err).toHaveBeenCalledWith("rate limited");
  });

  it("revealPassword feeds another action (create) into the same modal", async () => {
    const { wrapper } = makeWrapper();
    const { result } = renderHook(() => useMailboxPasswordReset(), { wrapper });

    act(() => result.current.revealPassword({ email: "new@ex.com", password: "P", title: "New" }));
    expect(result.current.reveal).toEqual({ email: "new@ex.com", password: "P", title: "New" });

    act(() => result.current.clearReveal());
    expect(result.current.reveal).toBeNull();
  });
});

describe("formatMailboxBytes", () => {
  it("uses KiB/MiB and drops the decimal for values >= 10 (the unified format)", () => {
    expect(formatMailboxBytes(0)).toBe("0 B");
    expect(formatMailboxBytes(null)).toBe("0 B");
    expect(formatMailboxBytes(512)).toBe("512 B");
    expect(formatMailboxBytes(500 * 1024 * 1024)).toBe("500 MiB");
    expect(formatMailboxBytes(1.5 * 1024 * 1024 * 1024)).toBe("1.5 GiB");
  });
});

describe("MailboxChangePasswordModal", () => {
  const target = { id: "mb-1", email: "a@ex.com", title: "T" };

  // Hook + modal wired the way the three surfaces wire them.
  function Harness() {
    const pw = useMailboxPasswordReset();
    harness = pw;
    return (
      <>
        <button onClick={() => pw.startChange(target)}>open</button>
        <MailboxChangePasswordModal
          target={pw.changeTarget}
          onClose={pw.closeChange}
          rotate={pw.rotate}
          busy={pw.rotatingId !== null}
        />
        <MailboxPasswordRevealModal reveal={pw.reveal} onClose={pw.clearReveal} />
      </>
    );
  }
  let harness: ReturnType<typeof useMailboxPasswordReset>;

  function mount() {
    const { wrapper: Wrapper } = makeWrapper();
    render(
      <Wrapper>
        <Harness />
      </Wrapper>,
    );
    fireEvent.click(screen.getByText("open"));
  }
  const submitBtn = (name: RegExp) => screen.getByRole("button", { name });

  beforeEach(() => success.mockReset());

  it("Generate sends no new_password and shows the generated one", async () => {
    post.mockResolvedValue({ data: { password: "GEN-pw-123" } });
    mount();
    fireEvent.click(submitBtn(/generate and change/i));
    await waitFor(() => expect(harness.reveal?.password).toBe("GEN-pw-123"));
    expect(post).toHaveBeenCalledWith("/mailboxes/mb-1/rotate-password", { new_password: "" });
  });

  it("Set a password keeps submit disabled until both fields match and the rule holds", () => {
    mount();
    fireEvent.click(screen.getByLabelText(/set a password/i));
    const pw = screen.getByLabelText("New password");
    const confirm = screen.getByLabelText("Confirm new password");
    const btn = submitBtn(/^change password$/i) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    fireEvent.change(pw, { target: { value: "short" } });
    fireEvent.change(confirm, { target: { value: "short" } });
    expect(btn.disabled).toBe(true); // matches, but under 8 characters
    fireEvent.change(pw, { target: { value: "Typed-pass-42" } });
    expect(btn.disabled).toBe(true); // confirm no longer matches
    fireEvent.change(confirm, { target: { value: "Typed-pass-42" } });
    expect(btn.disabled).toBe(false);
    fireEvent.change(pw, { target: { value: "Typed\tpass-42" } });
    fireEvent.change(confirm, { target: { value: "Typed\tpass-42" } });
    expect(btn.disabled).toBe(true); // control character
  });

  it("Set a password sends new_password, reveals nothing, and leaves no password in the mutation after close", async () => {
    post.mockResolvedValue({ data: {} });
    mount();
    fireEvent.click(screen.getByLabelText(/set a password/i));
    fireEvent.change(screen.getByLabelText("New password"), { target: { value: "Typed-pass-42" } });
    fireEvent.change(screen.getByLabelText("Confirm new password"), { target: { value: "Typed-pass-42" } });
    fireEvent.click(submitBtn(/^change password$/i));
    await waitFor(() => expect(success).toHaveBeenCalledTimes(1));
    expect(post).toHaveBeenCalledWith("/mailboxes/mb-1/rotate-password", { new_password: "Typed-pass-42" });
    expect(harness.reveal).toBeNull();
    // The modal closed after success: no password in the mutation's state.
    await waitFor(() => expect(harness.changeTarget).toBeNull());
    expect(harness.rotateMutation.variables).toBeUndefined();
  });

  it("a response that still carries a password shows it", async () => {
    post.mockResolvedValue({ data: { password: "SRV-pw-9" } });
    mount();
    fireEvent.click(screen.getByLabelText(/set a password/i));
    fireEvent.change(screen.getByLabelText("New password"), { target: { value: "Typed-pass-42" } });
    fireEvent.change(screen.getByLabelText("Confirm new password"), { target: { value: "Typed-pass-42" } });
    fireEvent.click(submitBtn(/^change password$/i));
    await waitFor(() => expect(harness.reveal?.password).toBe("SRV-pw-9"));
  });

  it("422 shows the server's detail, 429 the retry text, and neither prints the typed password", async () => {
    mount();
    fireEvent.click(screen.getByLabelText(/set a password/i));
    fireEvent.change(screen.getByLabelText("New password"), { target: { value: "Typed-pass-42" } });
    fireEvent.change(screen.getByLabelText("Confirm new password"), { target: { value: "Typed-pass-42" } });
    post.mockRejectedValueOnce({
      response: { status: 422, data: { error: "weak_password", detail: "rule text" } },
      config: { data: '{"new_password":"Typed-pass-42"}' },
    });
    fireEvent.click(submitBtn(/^change password$/i));
    await waitFor(() => expect(err).toHaveBeenCalledWith("rule text"));
    post.mockRejectedValueOnce({ response: { status: 429, data: {} }, config: { data: "x" } });
    fireEvent.click(await screen.findByRole("button", { name: /change password$/i }));
    await waitFor(() => expect(err).toHaveBeenCalledWith("Too many attempts, try again in a minute"));
    for (const call of err.mock.calls) expect(JSON.stringify(call)).not.toContain("Typed-pass-42");
  });

  it("closing the modal clears the fields and the mutation's variables", async () => {
    post.mockRejectedValue({ response: { status: 422, data: { detail: "rule" } } });
    mount();
    fireEvent.click(screen.getByLabelText(/set a password/i));
    fireEvent.change(screen.getByLabelText("New password"), { target: { value: "Typed-pass-42" } });
    fireEvent.change(screen.getByLabelText("Confirm new password"), { target: { value: "Typed-pass-42" } });
    fireEvent.click(submitBtn(/^change password$/i));
    await waitFor(() => expect(err).toHaveBeenCalled());
    expect(harness.rotateMutation.variables).toEqual({ id: "mb-1", new_password: "Typed-pass-42" });
    fireEvent.click(screen.getByRole("button", { name: /cancel/i }));
    await waitFor(() => expect(harness.rotateMutation.variables).toBeUndefined());
    fireEvent.click(screen.getByText("open"));
    fireEvent.click(screen.getByLabelText(/set a password/i));
    expect((screen.getByLabelText("New password") as HTMLInputElement).value).toBe("");
  });
});
