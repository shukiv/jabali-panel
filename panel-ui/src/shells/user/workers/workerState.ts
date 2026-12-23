// workerState.ts — the state tag of a worker row, from its row and its systemd status.
import type { Worker, WorkerStatus } from "../../../hooks/useWorkers";

export type StateKey = "running" | "restarting" | "failed" | "stopped" | "disabled";

export const STATE_COLOR: Record<StateKey, string> = {
  running: "green",
  restarting: "orange",
  failed: "red",
  stopped: "default",
  disabled: "default",
};

export function workerState(w: Worker, s: WorkerStatus | undefined): StateKey {
  if (!w.enabled) return "disabled";
  if (s?.active_state === "failed") return "failed";
  if (s?.active_state === "activating" || s?.sub_state === "auto-restart") return "restarting";
  if (s?.active_state === "active") return "running";
  return "stopped";
}
