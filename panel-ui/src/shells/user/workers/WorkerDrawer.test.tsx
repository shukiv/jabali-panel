// WorkerDrawer (GH #2878 piece 3): the create body, the edit prefill with env
// values, env sent only when changed, and the server's errors shown.
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../apiClient", async () => {
  const kit = await import("./testkit");
  return { apiClient: kit.api };
});

import { WorkerDrawer } from "./WorkerDrawer";
import { api, apiError, renderWithClient, worker } from "./testkit";

const noop = () => {};
const field = (id: string) => document.querySelector(`#${id}`) as HTMLInputElement;
const type = (id: string, value: string) => fireEvent.change(field(id), { target: { value } });

beforeEach(() => {
  for (const f of Object.values(api)) f.mockReset();
  api.post.mockResolvedValue({ data: worker() });
  api.patch.mockResolvedValue({ data: worker() });
});

describe("WorkerDrawer create", () => {
  it("posts the command as one string with the defaults and no empty limits", async () => {
    const onSaved = vi.fn();
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={onSaved} />);
    type("name", "queue");
    type("command", "  node /home/u/app/worker.js --flag  ");
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(api.post).toHaveBeenCalledTimes(1);
    expect(api.post.mock.calls[0]).toEqual([
      "/workers",
      {
        name: "queue",
        command: "node /home/u/app/worker.js --flag",
        restart: "on-failure",
        restart_sec: 5,
        enabled: true,
      },
    ]);
  });

  it("sends the limits and env that were filled in", async () => {
    const onSaved = vi.fn();
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={onSaved} />);
    type("name", "queue");
    type("command", "node app.js");
    type("workdir", "/home/u/app");
    type("memory_max_mb", "256");
    type("cpu_quota_pct", "150");
    fireEvent.click(screen.getByRole("button", { name: /Add variable/ }));
    type("env_0_name", "MODE");
    type("env_0_value", "prod");
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(api.post.mock.calls[0][1]).toMatchObject({
      workdir: "/home/u/app",
      memory_max_mb: 256,
      cpu_quota_pct: 150,
      env: { MODE: "prod" },
    });
  });

  it("does not post a name that is empty", async () => {
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={noop} />);
    type("command", "node app.js");
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    await screen.findByText("Please enter a name");
    expect(api.post).not.toHaveBeenCalled();
  });

  it("shows a 422 detail from the server", async () => {
    api.post.mockRejectedValue(apiError(422, "command_invalid", "workerops: invalid command: '#' is not allowed"));
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={noop} />);
    type("name", "queue");
    type("command", "node app.js");
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByText(/The command is not valid\..*'#' is not allowed/)).toBeInTheDocument();
  });

  it("shows the sentence of a 409 account_contained", async () => {
    api.post.mockRejectedValue(
      apiError(409, "account_contained", "the account is contained: its workers don't run until the containment is released"),
    );
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={noop} />);
    type("name", "queue");
    type("command", "node app.js");
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByText(/The account is contained\..*until the containment is released/)).toBeInTheDocument();
  });
});

describe("WorkerDrawer edit", () => {
  const existing = worker({ memory_max_mb: 512 });
  const stored = worker({ memory_max_mb: 512, env: { A: "1", B: "two" } });

  beforeEach(() => {
    api.get.mockImplementation((url: string) =>
      url === "/workers/w1" ? Promise.resolve({ data: stored }) : Promise.reject(new Error(`unexpected GET ${url}`)),
    );
  });

  it("prefills from GET /workers/:id, env values included", async () => {
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={noop} existing={existing} />);
    await waitFor(() => expect(field("name").value).toBe("queue"));
    expect(field("command").value).toBe("node /home/u/app/worker.js");
    expect(field("env_0_name").value).toBe("A");
    expect(field("env_0_value").value).toBe("1");
    expect(field("env_1_name").value).toBe("B");
    expect(field("env_1_value").value).toBe("two");
    expect(field("memory_max_mb").value).toBe("512");
  });

  it("leaves env and command out of the PATCH when they were not touched", async () => {
    const onSaved = vi.fn();
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={onSaved} existing={existing} />);
    await waitFor(() => expect(field("name").value).toBe("queue"));
    type("name", "renamed");
    fireEvent.click(screen.getByRole("button", { name: "Update" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const [url, body] = api.patch.mock.calls[0];
    expect(url).toBe("/workers/w1");
    expect(body).toMatchObject({ name: "renamed", memory_max_mb: 512 });
    expect(body).not.toHaveProperty("env");
    expect(body).not.toHaveProperty("command");
  });

  it("sends the whole env when a value changed", async () => {
    const onSaved = vi.fn();
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={onSaved} existing={existing} />);
    await waitFor(() => expect(field("env_0_value").value).toBe("1"));
    type("env_0_value", "9");
    fireEvent.click(screen.getByRole("button", { name: "Update" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(api.patch.mock.calls[0][1].env).toEqual({ A: "9", B: "two" });
  });

  it("sends 0 for a limit that was set and is now cleared", async () => {
    const onSaved = vi.fn();
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={onSaved} existing={existing} />);
    await waitFor(() => expect(field("memory_max_mb").value).toBe("512"));
    type("memory_max_mb", "");
    fireEvent.click(screen.getByRole("button", { name: "Update" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(api.patch.mock.calls[0][1].memory_max_mb).toBe(0);
    expect(api.patch.mock.calls[0][1]).not.toHaveProperty("cpu_quota_pct");
  });
});

describe("WorkerDrawer edit without visible env values", () => {
  it("shows the names read-only and never sends env", async () => {
    const onSaved = vi.fn();
    const hidden = worker({ env_names: ["DB_PASS"] });
    api.get.mockResolvedValue({ data: hidden });
    renderWithClient(<WorkerDrawer open onClose={noop} onSaved={onSaved} existing={hidden} />);
    await waitFor(() => expect(field("name").value).toBe("queue"));
    expect(screen.getByText("DB_PASS")).toBeInTheDocument();
    expect(field("env_0_name")).toBeNull();
    expect(field("env_0_value")).toBeNull();
    expect(screen.queryByRole("button", { name: /Add variable/ })).toBeNull();
    fireEvent.mouseDown(screen.getByRole("combobox"));
    fireEvent.click(await screen.findByText("Always"));
    fireEvent.click(screen.getByRole("button", { name: "Update" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(api.patch.mock.calls[0][1]).toMatchObject({ restart: "always" });
    expect(api.patch.mock.calls[0][1]).not.toHaveProperty("env");
  });
});
