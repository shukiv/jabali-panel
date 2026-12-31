import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ConfigProvider } from "antd";
import { expect, it } from "vitest";

import { PythonAppsPage } from "./PythonAppsPage";
import type { PythonApp } from "./usePythonApps";

function renderPage(apps: PythonApp[] = []) {
  const client = new QueryClient({ defaultOptions: { queries: { enabled: false, staleTime: Infinity } } });
  client.setQueryData(["server-capabilities"], { python_apps_enabled: true, node_apps_enabled: true });
  client.setQueryData(["python-app-node-versions"], []);
  client.setQueryData(["python-apps"], apps);
  client.setQueryData(["domains", "for-pyapps"], [{ id: "dom1", name: "example.com" }]);
  render(
    <QueryClientProvider client={client}>
      <ConfigProvider theme={{ token: { motion: false } }}>
        <PythonAppsPage />
      </ConfigProvider>
    </QueryClientProvider>,
  );
}

async function openCreatePath() {
  renderPage();
  fireEvent.click(screen.getByRole("button", { name: /Create app/ }));
  return screen.findByPlaceholderText("/");
}

it("explains folder paths in the create form and clears the error for a URL path", async () => {
  const path = await openCreatePath();
  expect.soft(path).toHaveAccessibleName(/URL path/);
  fireEvent.change(path, { target: { value: "/home/x" } });
  await waitFor(() => expect(screen.getByText(/not a folder/)).toBeVisible());

  fireEvent.change(path, { target: { value: "/app" } });
  await waitFor(() => expect(screen.queryByText(/not a folder/)).not.toBeInTheDocument());
  expect(path).not.toHaveAttribute("aria-invalid", "true");
});

it("allows clearing the URL path to use the whole site", async () => {
  const path = await openCreatePath();
  fireEvent.change(path, { target: { value: "app" } });
  await waitFor(() => expect(screen.getByText(/must be a web path/)).toBeVisible());

  fireEvent.change(path, { target: { value: "" } });
  await waitFor(() => expect(screen.queryByText(/must be a web path/)).not.toBeInTheDocument());
  expect(path).not.toHaveAttribute("aria-invalid", "true");
});

async function openDetails(overrides: Partial<PythonApp> = {}) {
  renderPage([{
    id: "app1",
    user_id: "u1",
    domain_id: "dom1",
    name: "Reports",
    runtime: "python",
    python_version: "3.12",
    app_root: "/home/u/apps/reports",
    app_type: "wsgi",
    entrypoint: "main:app",
    base_uri: "/",
    loopback_port: 20007,
    status: "running",
    created_at: "2026-01-01T12:00:00Z",
    ...overrides,
  }]);
  fireEvent.click(screen.getByRole("button", { name: /Details/ }));
  const dialog = await screen.findByRole("dialog", { name: /Details/ });
  await waitFor(() => expect(dialog).toBeVisible());
  return within(dialog);
}

it("shows the root URL path, directory and port in read-only app details", async () => {
  const details = await openDetails();
  expect(within(details.getByRole("row", { name: /^URL path/ })).getByText("/")).toBeVisible();
  expect(within(details.getByRole("row", { name: /^App directory/ })).getByText("/home/u/apps/reports")).toBeVisible();
  expect(within(details.getByRole("row", { name: /^Port/ })).getByText("20007")).toBeVisible();
  expect(details.getByText("example.com")).toBeVisible();
  expect(details.getByText("Python 3.12")).toBeVisible();
  expect(details.getByText("WSGI")).toBeVisible();
  expect(details.getByText("main:app")).toBeVisible();
  expect(details.queryByRole("textbox")).not.toBeInTheDocument();
  fireEvent.click(details.getByText("Close"));
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
});

it("shows configured static and media mappings and the Node.js script", async () => {
  const details = await openDetails({
    runtime: "node", python_version: "24", app_type: "node", entrypoint: "dist/server.js",
    static_url: "/static", static_root: "public", media_url: "/media", media_root: "uploads",
  });
  expect(details.getByRole("row", { name: /^Static files/ })).toHaveTextContent("/static → public");
  expect(details.getByRole("row", { name: /^Media files/ })).toHaveTextContent("/media → uploads");
  expect(details.getByText("Node.js 24")).toBeVisible();
  expect(details.getByRole("row", { name: /^Entrypoint/ })).toHaveTextContent("dist/server.js");
});

it("shows missing mappings and port without a Last error row", async () => {
  const details = await openDetails({ loopback_port: undefined });
  expect(details.getByRole("row", { name: /^Static files/ })).toHaveTextContent("Not set");
  expect(details.getByRole("row", { name: /^Media files/ })).toHaveTextContent("Not set");
  expect(details.getByRole("row", { name: /^Port/ })).toHaveTextContent("—");
  expect(details.queryByText("Last error")).not.toBeInTheDocument();
});

it("shows the last error as plain text for a failed npm app", async () => {
  const details = await openDetails({
    runtime: "node", python_version: "22", app_type: "npm", entrypoint: "start",
    status: "failed", last_error: "Missing <script> in package.json",
  });
  expect(details.getByRole("row", { name: /^npm script/ })).toHaveTextContent("start");
  expect(details.getByText("failed")).toBeVisible();
  expect(details.getByRole("row", { name: /^Last error/ })).toHaveTextContent("Missing <script> in package.json");
});
