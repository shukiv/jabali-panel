import { act, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { useMigrationStream } from "./useMigrationStream";

type Listener = (event: Event) => void;
class FakeEventSource {
  static instances: FakeEventSource[] = [];
  static CLOSED = 2;
  listeners = new Map<string, Listener>();
  readyState = 1;
  closed = false;
  constructor(_url: string) { FakeEventSource.instances.push(this); }
  addEventListener(name: string, listener: EventListenerOrEventListenerObject) {
    this.listeners.set(name, listener as Listener);
  }
  close() { this.closed = true; }
  snapshot(id: string, state = "failed") {
    const job = { id, state };
    this.listeners.get("snapshot")?.({ data: JSON.stringify({ job, stages: [] }) } as MessageEvent);
  }
}

function Probe({ id }: { id: string }) {
  const stream = useMigrationStream(id);
  return <div data-testid="data">{stream.data?.job.id ?? "empty"}</div>;
}

function renderProbe(id: string) {
  const { rerender } = render(<Probe id={id} />);
  return { rerender: (next: string) => rerender(<Probe id={next} />) };
}

describe("useMigrationStream", () => {
  beforeEach(() => {
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
  });

  it("clears the previous job when the id changes and ignores other job snapshots", () => {
    const view = renderProbe("job-a");
    act(() => FakeEventSource.instances[0].snapshot("job-a"));
    expect(screen.getByTestId("data")).toHaveTextContent("job-a");

    view.rerender("job-b");
    expect(screen.getByTestId("data")).toHaveTextContent("empty");
    act(() => FakeEventSource.instances.at(-1)?.snapshot("job-a"));
    expect(screen.getByTestId("data")).toHaveTextContent("empty");
    act(() => FakeEventSource.instances.at(-1)?.snapshot("job-b", "running"));
    expect(screen.getByTestId("data")).toHaveTextContent("job-b");
  });
});
