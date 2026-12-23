// workerErrors.ts — maps a panel-api workers error ({error, detail?}) to a
// translated message. `detail` is a fixed server sentence, never an input
// value, so it is shown as is.
import type { TFunction } from "i18next";

export interface WorkerErrorBody {
  error?: string;
  detail?: string;
}

export const errorBody = (err: unknown): WorkerErrorBody & { status?: number } => {
  const r = (err as { response?: { status?: number; data?: WorkerErrorBody } } | undefined)?.response;
  return { status: r?.status, error: r?.data?.error, detail: r?.data?.detail };
};

export const isShellNotAllowed = (err: unknown): boolean => errorBody(err).error === "shell_not_allowed";

export function workerErrorMessage(err: unknown, t: TFunction): string {
  const { error, detail } = errorBody(err);
  const known = error ? t(`workers.errors.${error}`, { defaultValue: "" }) : "";
  const headline = known || t("workers.errors.generic");
  return detail && error !== "shell_not_allowed" ? `${headline} ${detail}` : headline;
}
