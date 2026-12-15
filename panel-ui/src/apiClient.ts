// apiClient.ts — the one axios instance the whole SPA uses.
//
// M20: authentication is entirely cookie-based via Kratos. The browser
// automatically attaches the `ory_kratos_session` cookie on same-origin
// requests (we serve /.ory/* and /api/v1/* from the same vhost for
// exactly this reason — see install/nginx/.ory-location.conf and the
// panel's main vhost block). There is no bearer token in JavaScript;
// the refresh dance is gone. When Kratos rejects the session, /api/v1/*
// returns 401 and the caller lets Refine's authProvider.onError route
// to /login.

import axios, { type AxiosError } from "axios";

const API_BASE = "/api/v1";

export const apiClient = axios.create({
  baseURL: API_BASE,
  withCredentials: true, // send the Kratos session cookie
  // Default network-hang guard so a dropped proxy/connection can't freeze
  // <Authenticated>'s check() forever and blank the SPA. GH #1410: 15s was too
  // tight — synchronous agent operations (adding a domain, etc.) legitimately
  // run longer and were failing with "timeout of 15000ms exceeded". 60s keeps
  // the guard while covering those; genuinely long-running work (uploads,
  // restores) opts out per-request with `timeout: 0` and its own progress/poll.
  timeout: 60000,
});

// ADR-0128 — inject the admin act-as grant id on every request when one is
// active (per-tab sessionStorage). Read inline (not via impersonation.ts) to
// avoid an import cycle. panel-api ignores it unless the real Kratos cookie is
// an admin who owns the grant.
apiClient.interceptors.request.use((config) => {
  try {
    const raw = sessionStorage.getItem("jabali_act_as");
    if (raw) {
      const grant = JSON.parse(raw) as { id?: string };
      if (grant?.id) {
        config.headers = config.headers ?? {};
        config.headers["X-Jabali-Act-As"] = grant.id;
      }
    }
  } catch {
    // sessionStorage unavailable — proceed without the header
  }
  return config;
});

apiClient.interceptors.response.use(
  (resp) => resp,
  (err: AxiosError) => {
    // JAB-177: rewrite a demo write-guard rejection to a friendly sentence at
    // this one choke point (see friendlyDemoError) so every rendering path
    // shows readable copy instead of the raw "demo_mode" code.
    friendlyDemoError(
      err.response?.status,
      err.response?.data as { error?: string; detail?: string } | undefined,
    );

    // A dead/expired/foreign act-as grant: drop the grant and bounce back to
    // the admin view rather than silently continuing as the admin.
    const data = err.response?.data as { error?: string } | undefined;
    if (err.response?.status === 403 && data?.error === "impersonation_invalid") {
      try {
        sessionStorage.removeItem("jabali_act_as");
      } catch {
        // ignore
      }
      if (typeof window !== "undefined") {
        window.location.assign("/jabali-admin");
      }
    }

    // JAB-380 recent-auth step-up: a root-privileged surface (admin File
    // Manager / Root Terminal) rejected the request because the Kratos session
    // wasn't authenticated recently enough. Send the user through a Kratos
    // refresh login, then Kratos returns them to the current page to retry.
    // `stepup_unavailable` (API-token / impersonated callers) is NOT redirected
    // — there is no interactive session to refresh; it surfaces as a message.
    if (err.response?.status === 403 && data?.error === "stepup_required") {
      stepUpRedirect();
    }

    return Promise.reject(normalizeError(err));
  },
);

/**
 * JAB-380: redirect the browser through a Kratos *refresh* login for a
 * recent-auth (step-up) challenge on the root File Manager / Root Terminal.
 * Kratos re-authenticates the existing session (bumping authenticated_at) and
 * the panel's Login page returns the user to where they were, to repeat the
 * action against a now-fresh session.
 *
 * The return path is carried in sessionStorage `post_login_return_to`, NOT the
 * Kratos `return_to` query — that query is dropped on the
 * /self-service/login/browser → /login hop (see the M20.1 note in Login.tsx).
 * This mirrors MyProfile's refresh-flow escalation exactly. The stashed value
 * is a path (starts with "/") so it satisfies Login.tsx's same-origin guard;
 * the query is still appended belt-and-braces. Exported for tests; guarded so
 * it is inert during SSR/tests without a window.
 */
export function stepUpRedirect(): void {
  if (typeof window === "undefined" || !window.location) return;
  const returnTo = window.location.pathname + window.location.search;
  try {
    sessionStorage.setItem("post_login_return_to", returnTo);
  } catch {
    // sessionStorage unavailable — the refresh still works; the user just
    // lands on their role home instead of back on this exact page.
  }
  const url =
    "/.ory/self-service/login/browser?refresh=true&return_to=" +
    encodeURIComponent(returnTo);
  window.location.assign(url);
}

/**
 * JAB-177: the demo write-guard rejects every write with
 * 403 {"error":"demo_mode"}. Call sites vary — some show err.message
 * (normalized below), some read response.data.error/.detail raw — so a handful
 * surfaced the literal "demo_mode" code, which reads like a bug on the public
 * demo. Rewrite the body IN PLACE to a friendly sentence (preferring the
 * backend-supplied banner detail) so every rendering path shows readable copy.
 * Returns true when it applied. Exported for tests.
 */
export function friendlyDemoError(
  status: number | undefined,
  data: { error?: string; detail?: string } | undefined,
): boolean {
  if (status !== 403 || !data || data.error !== "demo_mode") return false;
  const friendly =
    data.detail && data.detail !== "demo_mode"
      ? data.detail
      : "This is a read-only demo — changes are disabled.";
  data.error = friendly;
  data.detail = friendly;
  return true;
}

/**
 * Normalize axios errors by extracting the backend's structured error response.
 * Converts {"error":"domain_already_exists","detail":"..."} into a readable message.
 * Refine's notification provider will call err.message, so we set that field.
 */
function normalizeError(err: AxiosError): AxiosError {
  const status = err.response?.status;
  const data = err.response?.data as { error?: string; detail?: string } | undefined;
  const code = data?.error;
  const detail = data?.detail;

  // Prefer detail field if present, else humanize the error code, else fallback to original message.
  const message =
    detail ??
    (code ? humanizeErrorCode(code) : undefined) ??
    err.message ??
    `Request failed with status ${status ?? "unknown"}`;

  // Copy the error to preserve status, response, etc, but override the message.
  const wrapped = new Error(message) as AxiosError;
  wrapped.name = err.name;
  wrapped.config = err.config;
  wrapped.code = err.code;
  wrapped.request = err.request;
  wrapped.response = err.response;
  wrapped.isAxiosError = err.isAxiosError;
  wrapped.status = err.status;
  wrapped.toJSON = err.toJSON.bind(err);

  return wrapped;
}

/** Return the same human-readable message the response interceptor exposes. */
export function getApiErrorMessage(err: unknown): string {
  if (axios.isAxiosError(err)) return normalizeError(err).message;
  if (err instanceof Error && err.message) return err.message;
  return "Request failed";
}

/**
 * Human-friendly messages for common backend error codes.
 * Falls back to the code with underscores replaced by spaces if not found.
 */
function humanizeErrorCode(code: string): string {
  const messages: Record<string, string> = {
    domain_already_exists: "That domain is already taken",
    domain_quota_exceeded: "Your plan doesn't allow more domains",
    admin_cannot_host: "Admins can't host domains — create a regular user first",
    os_user_exists:
      "A server account with this name already exists and was not created by the panel. Choose a different username.",
    os_account_exists:
      "A server account with this name already exists and was not created by the panel. Choose a different username.",
    admin_has_no_os_account: "This user is an admin and has no OS account",
    cannot_delete_self: "You can't delete your own account",
    cannot_delete_last_admin: "Can't delete the last admin",
    unauthenticated: "Please log in again",
    missing_session: "Please log in again",
    invalid_session: "Session expired — please log in again",
    identity_service_unavailable: "Identity service temporarily unavailable — try again shortly",
    validation_failed: "Some fields are invalid",
    stepup_required: "Re-authenticate to continue — redirecting you to sign in again…",
    stepup_unavailable:
      "This action needs an interactive browser session with a recent login (API tokens and act-as sessions can't perform it)",
    internal: "Something went wrong on the server",
    agent_error:
      "The server's host agent failed — details are in the server logs (journalctl -u jabali-panel / -u jabali-agent)",
    home_missing:
      "This account's home folder is missing on the server. An administrator can recreate it with Reprovision on the user's page.",
    agent_unavailable: "The server agent is unavailable — try again shortly",
    cannot_derive_username: "This user has no server username and cannot be reprovisioned",
    password_too_long: "The password is too long for the server account",
    upload_unreachable:
      "The server could not reach the report upload service (enclosed.jabali-panel.com) — check outbound HTTPS/DNS from the server, then retry",
    agent_timeout: "The operation timed out on the server — try again shortly",
    // A per-address or per-user rate limit (429), e.g. too many sign-in links
    // to phpMyAdmin, Adminer or webmail in a row.
    rate_limited: "Too many requests — wait a few seconds and try again",
    // GH #2276: Composer runs.
    composer_requires_package: "Composer runs come with a hosting package, and this account has none",
    composer_not_in_package: "Your hosting package doesn't include Composer runs",
    composer_run_finished: "That Composer run has already finished",
    run_not_found: "That Composer run no longer exists",
    reseller_is_admin: "An admin account can't be a reseller",
    reseller_is_customer: "A reseller customer can't become a reseller",
    reseller_no_username: "This account needs a username to become a reseller",
    not_reseller: "This account is not a reseller",
    reseller_has_customers: "Detach the reseller's customers before removing the role",
    reseller_package_unlimited: "An unlimited package can't be offered by a reseller",
    package_not_allowed: "That package isn't allowed for this reseller",
    customer_needs_package: "Give this account an allowed hosting package before attaching it",
    reseller_quota_exceeded: "This change would exceed the reseller's quota",
    customer_is_admin: "An admin account can't be a reseller customer",
    customer_is_reseller: "A reseller can't be another reseller's customer",
    customer_is_self: "A reseller can't be its own customer",
    customer_has_other_reseller: "This account already belongs to another reseller",
    invalid_quota: "Quota values are outside the allowed range",
    invalid_package_ids: "Package IDs must be unique valid IDs, with at most 100 packages",
    invalid_user_id: "That account ID is invalid",
    customer_not_found: "This account is not attached to this reseller",
    user_not_found: "That user could not be found",
    not_found: "That resource could not be found",
  };
  return messages[code] ?? code.replace(/_/g, " ");
}

/**
 * Initiate phpMyAdmin SSO by issuing a redirect token for the given database.
 * Returns the URL to navigate to in the same tab.
 * The URL contains a live credential token and must not be logged.
 */
export async function ssoPhpMyAdmin(
  databaseId: string,
): Promise<{ redirect_url: string }> {
  const resp = await apiClient.post<{ redirect_url: string }>(
    "/sso/phpmyadmin",
    { database_id: databaseId },
  );
  return resp.data;
}

/**
 * Initiate Adminer SSO (M37 Phase 4) — engine-aware bridge for both
 * MariaDB and PostgreSQL. Backend resolves engine from the database
 * row and provisions the appropriate shadow account before minting
 * the token. Returned URL points at /jabali-adminer/?token=...
 */
export async function ssoAdminer(
  databaseId: string,
): Promise<{ redirect_url: string }> {
  const resp = await apiClient.post<{ redirect_url: string }>(
    "/sso/adminer",
    { database_id: databaseId },
  );
  return resp.data;
}

/**
 * Download a one-shot SQL dump of the given database (GH #1045).
 * The backend writes the dump to a scratch file and streams it, so a
 * large database can take far longer than the axios 15s default —
 * timeout: 0 opts this request out. The filename is recovered from the
 * server's RFC 6266 Content-Disposition so the save-as matches what a
 * direct navigation download would produce.
 */
export async function downloadDatabaseBackup(
  databaseId: string,
): Promise<{ blob: Blob; filename: string }> {
  const resp = await apiClient.get<Blob>(`/databases/${databaseId}/backup`, {
    responseType: "blob",
    timeout: 0,
  });
  const cd = resp.headers["content-disposition"] as string | undefined;
  const m = cd?.match(/filename\*?=(?:UTF-8''|")?([^";]+)/i);
  const filename = m
    ? decodeURIComponent(m[1].replace(/"$/, ""))
    : "database.sql";
  return { blob: resp.data, filename };
}

/**
 * Progress snapshot for a database restore-from-file upload (GH #1044).
 * `frac` is 0..1 of the upload; `rate`/`estimated` come from axios's
 * AxiosProgressEvent (bytes/sec and seconds-remaining) when available.
 * Progress covers only the upload leg — once the body is sent the server
 * runs the restore synchronously and reports no further events, so the
 * caller shows an indeterminate "Restoring…" state after frac reaches 1.
 */
export interface RestoreUploadProgress {
  frac: number;
  loaded: number;
  total: number;
  rate?: number;
  estimated?: number;
}

/**
 * Restore a single database from an uploaded .sql dump (GH #1045).
 * Multipart field name is "file" (server contract; the app cap is the
 * admin `upload_max_size_mb`). The restore runs synchronously server-side
 * (the agent loads the dump), so the request uses no client timeout; the
 * server clears its own read/write deadlines for this route (GH #1044).
 * `onProgress` fires during the upload leg for the progress modal.
 */
export async function restoreDatabaseUpload(
  databaseId: string,
  file: File,
  onProgress?: (p: RestoreUploadProgress) => void,
): Promise<void> {
  const form = new FormData();
  form.append("file", file);
  await apiClient.post(`/databases/${databaseId}/restore`, form, {
    timeout: 0,
    onUploadProgress: (e) => {
      if (!onProgress) return;
      const total = e.total ?? file.size;
      onProgress({
        frac: total > 0 ? Math.min(1, e.loaded / total) : 0,
        loaded: e.loaded,
        total,
        rate: e.rate,
        estimated: e.estimated,
      });
    },
  });
}

// GH #1323: chunked restore upload. Cloudflare's Free plan rejects any single
// request body over 100 MB, so a large dump 413s at the edge regardless of the
// panel's own cap. Above the threshold we upload the dump as sequential
// octet-stream chunks (like the File Manager), reassembled server-side, so no
// single request reaches 100 MB. Small dumps keep the one-shot multipart path.
//
// GH #1044: chunks are raw octet-stream bodies (no base64/multipart inflation),
// the panel nginx allows 10 GB, and the server streams each chunk straight to
// disk — so the only ceiling is Cloudflare's 100 MB. 80 MB keeps a comfortable
// ~20 MB margin under that while cutting the request count ~8x vs the old 10 MB
// (a 2.7 GB dump drops from ~270 requests to ~34), which matters a lot on fast
// links where per-request latency dominated. Note it stays below the 90 MB
// single-shot threshold, which already sends bigger single requests via CF.
// GH #1410: one upload chunk size across the whole panel. The File Manager
// upload and the DB restore both send 80 MB chunks so a big upload uses ~8x
// fewer requests (a 600 MB file → ~8 chunks, not 60) while staying under the
// ~100 MB Cloudflare/proxy body cap that chunking exists to dodge. Exported so
// UploadDrawer / filesApi use the exact same value — the reporter's "same limit
// everywhere", and a single lever so the two paths can never drift again.
export const UPLOAD_CHUNK_BYTES = 80 * 1024 * 1024;
// Files at or below this upload as one request; above it they chunk. 90 MB keeps
// a single-shot POST safely under the CF cap (a ~100 MB multipart would exceed
// it once boundary overhead is added).
export const UPLOAD_SINGLE_SHOT_MAX = 90 * 1024 * 1024;

const RESTORE_CHUNK_SIZE = UPLOAD_CHUNK_BYTES;
const RESTORE_CHUNK_THRESHOLD = UPLOAD_SINGLE_SHOT_MAX;

function lsGet(k: string): string | null {
  try {
    return localStorage.getItem(k);
  } catch {
    return null;
  }
}
function lsSet(k: string, v: string): void {
  try {
    localStorage.setItem(k, v);
  } catch {
    /* private mode / quota — resume is a nicety, not required */
  }
}
function lsDel(k: string): void {
  try {
    localStorage.removeItem(k);
  } catch {
    /* noop */
  }
}

/**
 * Restore a database from a large dump via chunked upload (GH #1323).
 * Sends the file as sequential 10 MB octet-stream POSTs to /restore-chunk; the
 * final chunk (final=1) assembles and runs the restore server-side. Resumable:
 * an interrupted upload (keyed by db + file identity) reuses the upload_id and
 * skips ahead to the bytes already staged. `onProgress` reports cumulative
 * upload across chunks; once it reaches 1 the final request holds for the
 * server-side restore (the modal shows "Restoring…" then).
 */
export async function restoreDatabaseUploadChunked(
  databaseId: string,
  file: File,
  onProgress?: (p: RestoreUploadProgress) => void,
): Promise<void> {
  const chunkSize = RESTORE_CHUNK_SIZE;
  const totalChunks = Math.max(1, Math.ceil(file.size / chunkSize));
  const resumeKey = `jabali:dbrestore:${databaseId}|${file.name}|${file.size}|${file.lastModified}`;
  let uploadId = lsGet(resumeKey);
  let startChunk = 0;
  if (uploadId) {
    try {
      const r = await apiClient.get<{ written: number }>(
        `/databases/${databaseId}/restore-chunk-status`,
        { params: { upload_id: uploadId } },
      );
      // Round DOWN so a partial chunk is re-sent in full (the server seeks to
      // the offset before writing, so re-sending is safe).
      startChunk = Math.floor((r.data.written || 0) / chunkSize);
    } catch {
      uploadId = null;
      lsDel(resumeKey);
    }
  }
  if (!uploadId) {
    uploadId =
      typeof crypto !== "undefined" && "randomUUID" in crypto
        ? crypto.randomUUID()
        : `${Date.now()}-${Math.random().toString(36).slice(2)}`;
    lsSet(resumeKey, uploadId);
  }

  const started = Date.now();
  const report = (loaded: number) => {
    if (!onProgress) return;
    const elapsed = (Date.now() - started) / 1000;
    const rate = elapsed > 0 ? loaded / elapsed : undefined;
    const estimated = rate && rate > 0 ? (file.size - loaded) / rate : undefined;
    onProgress({
      frac: file.size > 0 ? Math.min(1, loaded / file.size) : 1,
      loaded: Math.min(loaded, file.size),
      total: file.size,
      rate,
      estimated,
    });
  };
  report(startChunk * chunkSize);

  for (let i = startChunk; i < totalChunks; i++) {
    const start = i * chunkSize;
    const end = Math.min(start + chunkSize, file.size);
    const blob = file.slice(start, end);
    const isLast = i === totalChunks - 1;
    const params = new URLSearchParams({
      upload_id: uploadId,
      offset: String(start),
      ...(isLast ? { final: "1" } : {}),
    });
    await apiClient.post(
      `/databases/${databaseId}/restore-chunk?${params.toString()}`,
      blob,
      {
        headers: { "Content-Type": "application/octet-stream" },
        timeout: 0,
        onUploadProgress: (e) => report(start + (e.loaded ?? 0)),
      },
    );
    report(end);
  }

  // GH #1323: the final chunk returned 202 — the restore now runs detached
  // server-side (so no single request spans Cloudflare's ~100s origin timeout).
  // Poll restore-status until it finishes; the modal's "Restoring…" leg (frac is
  // already 1) reflects the real outcome. Ceiling matches the server's 60-min cap.
  report(file.size);
  const deadline = Date.now() + 65 * 60 * 1000;
  for (;;) {
    await new Promise((res) => setTimeout(res, 2000));
    let status = "restoring";
    let failDetail = "";
    try {
      const s = await apiClient.get<{ status: string; error?: string }>(
        `/databases/${databaseId}/restore-status`,
        { params: { upload_id: uploadId } },
      );
      status = s.data.status;
      failDetail = s.data.error ?? "";
    } catch {
      // Transient poll error — keep trying until the deadline.
    }
    if (status === "done") break;
    // GH #1045: surface the real reason the restore failed (the loader's own
    // psql/pg_restore diagnostic) instead of a generic "restore_failed".
    if (status === "failed") throw new Error(failDetail || "restore_failed");
    if (Date.now() > deadline) throw new Error("restore_timeout");
  }
  lsDel(resumeKey);
}

/**
 * Restore a database from an uploaded dump, picking the transport by size
 * (GH #1323): a one-shot multipart POST for small dumps, chunked upload above
 * the threshold so large dumps aren't rejected by Cloudflare's 100 MB request
 * cap. Both drive the same RestoreUploadProgress modal.
 */
export async function restoreDatabaseUploadAuto(
  databaseId: string,
  file: File,
  onProgress?: (p: RestoreUploadProgress) => void,
): Promise<void> {
  if (file.size > RESTORE_CHUNK_THRESHOLD) {
    return restoreDatabaseUploadChunked(databaseId, file, onProgress);
  }
  return restoreDatabaseUpload(databaseId, file, onProgress);
}

// === GH #1408: restore from an uploaded backup archive (admin) ===

// GH #1993: the restore preflight — the backup checked against this server
// before Restore. A "block" check (a PHP version this server lacks) stops the
// restore; "warn" checks name what won't be restored as it is.
export interface RestorePreflightCheck {
  area: string;
  level: "ok" | "info" | "warn" | "block";
  message: string;
}

export interface RestorePreflight {
  blocked: boolean;
  checks: RestorePreflightCheck[];
}

// The inspect and preflight calls read the uploaded archive on the server,
// which can take up to about two minutes for a large one.
const INSPECT_TIMEOUT_MS = 140_000;

export interface UploadedBackupInfo {
  user: { id: string; username: string; email?: string; is_admin?: boolean };
  components: string[];
  // GH #1408 create-from-manifest: target_exists is false when the bundle's own
  // user isn't on this box yet (fresh-box DR); create_supported is true when the
  // server can create it (Packages wired). Both optional for old responses.
  target_exists?: boolean;
  create_supported?: boolean;
  // GH #1993 (admin): the restore preflight.
  preflight?: RestorePreflight;
}

// uploadBackupArchiveChunked streams a downloaded account backup .tar to the
// panel in chunks (reusing the DB-restore chunk transport so a hundreds-of-MB
// archive isn't rejected by a proxy body cap), and returns the upload_id to
// inspect + apply. No server-side resume — a failed upload just restarts.
export async function uploadBackupArchiveChunked(
  file: File,
  onProgress?: (p: RestoreUploadProgress) => void,
  base = "/admin/backups", // GH #1408: "/me/backups" for tenant self-service restore
): Promise<string> {
  const chunkSize = RESTORE_CHUNK_SIZE;
  const totalChunks = Math.max(1, Math.ceil(file.size / chunkSize));
  const uploadId =
    typeof crypto !== "undefined" && "randomUUID" in crypto
      ? crypto.randomUUID()
      : `${Date.now()}-${Math.random().toString(36).slice(2)}`;
  const started = Date.now();
  const report = (loaded: number) => {
    if (!onProgress) return;
    const elapsed = (Date.now() - started) / 1000;
    const rate = elapsed > 0 ? loaded / elapsed : undefined;
    onProgress({
      frac: file.size > 0 ? Math.min(1, loaded / file.size) : 1,
      loaded: Math.min(loaded, file.size),
      total: file.size,
      rate,
      estimated: rate && rate > 0 ? (file.size - loaded) / rate : undefined,
    });
  };
  for (let i = 0; i < totalChunks; i++) {
    const start = i * chunkSize;
    const end = Math.min(start + chunkSize, file.size);
    const isLast = i === totalChunks - 1;
    const params = new URLSearchParams({
      upload_id: uploadId,
      offset: String(start),
      ...(isLast ? { final: "1" } : {}),
    });
    await apiClient.post(
      `${base}/restore-upload?${params.toString()}`,
      file.slice(start, end),
      {
        headers: { "Content-Type": "application/octet-stream" },
        timeout: 0,
        onUploadProgress: (e) => report(start + (e.loaded ?? 0)),
      },
    );
    report(end);
  }
  report(file.size);
  return uploadId;
}

export async function inspectUploadedBackup(
  uploadId: string,
  base = "/admin/backups",
): Promise<UploadedBackupInfo> {
  const { data } = await apiClient.post<UploadedBackupInfo>(
    `${base}/restore-upload/inspect`,
    { upload_id: uploadId },
    { timeout: INSPECT_TIMEOUT_MS },
  );
  return data;
}

// GH #1993: a running upload restore's progress — its step, and what the step
// is doing when the server knows.
export interface RestoreProgress {
  step: number;
  steps: number;
  label: string;
  detail?: string;
  percent?: number;
}

export interface UploadedBackupRestoreResult {
  status: string;
  applied?: string[] | null;
  warnings?: string[] | null;
  metadata_errors?: string[] | null;
}

export interface UploadedRestoreOptions {
  createUser?: boolean;
  packageId?: string | null;
  overwrite?: boolean;
  // GH #1993: install the SSL certificates the backup carries, when they pass
  // the server's checks; off, Let's Encrypt issues new ones (admin only).
  keepCertificates?: boolean;
}

// uploadedRestoreBody is the restore request's option fields (exported for tests).
export function uploadedRestoreBody(opts?: UploadedRestoreOptions) {
  return {
    ...(opts?.createUser ? { create_user: true, package_id: opts.packageId ?? null } : {}),
    ...(opts?.overwrite ? { overwrite: true } : {}),
    ...(opts?.keepCertificates ? { keep_certificates: true } : {}),
  };
}

// applyUploadedBackupRestore kicks off the restore (202) and polls the status
// marker until it seals — the apply runs detached server-side so a minutes-long
// account restore doesn't span a proxy timeout (same shape as the DB restore).
export async function applyUploadedBackupRestore(
  uploadId: string,
  targetUsername: string,
  components: string[],
  base = "/admin/backups", // GH #1408: "/me/backups" forces target = the caller
  // GH #1408 create-from-manifest: when the target user doesn't exist yet,
  // createUser creates it from the bundle (admin only) with the chosen package.
  // GH #1993: overwrite replaces what the account already has; without it the
  // restore adds only what is missing.
  opts?: UploadedRestoreOptions,
  onProgress?: (p: RestoreProgress) => void,
): Promise<UploadedBackupRestoreResult> {
  await apiClient.post(
    `${base}/restore-upload/apply`,
    {
      upload_id: uploadId,
      target_username: targetUsername,
      components,
      ...uploadedRestoreBody(opts),
    },
  );
  const deadline = Date.now() + 65 * 60 * 1000; // matches the server's 60-min cap
  for (;;) {
    await new Promise((r) => setTimeout(r, 2500));
    let s: RestoreUploadStatus | null = null;
    try {
      const resp = await apiClient.get<RestoreUploadStatus>(
        `${base}/restore-upload/status`,
        { params: { upload_id: uploadId } },
      );
      s = resp.data;
    } catch {
      // transient poll error — keep trying until the deadline
    }
    if (s?.progress) onProgress?.(s.progress);
    if (s?.status === "done") {
      return { status: "ok", applied: s.applied, warnings: s.warnings };
    }
    if (s?.status === "failed") {
      throw new Error(s.error || "restore_failed");
    }
    if (Date.now() > deadline) throw new Error("restore_timeout");
  }
}

interface RestoreUploadStatus {
  status: string;
  applied?: string[];
  warnings?: string[];
  error?: string;
  progress?: RestoreProgress;
}

// === GH #1993: uploaded account backups kept on this server ===

export type UploadedBackupRetention = "keep" | "keep_7_days" | "delete_after_restore";

export interface UploadedBackup {
  id: string;
  file_name: string;
  size_bytes: number;
  account_username: string;
  account_email: string;
  components: string[];
  retention: UploadedBackupRetention;
  expires_at: string | null;
  uploaded_by: string;
  // "" (never restored), "restoring", "done" or "failed".
  restore_status: string;
  restore_started_at: string | null;
  restored_at: string | null;
  restore_target: string;
  restore_result?: { applied?: string[]; warnings?: string[]; error?: string };
  // While a restore runs: its progress by step.
  restore_progress?: RestoreProgress;
  file_present: boolean;
  // Detail and register only: whether account_username exists here.
  target_exists?: boolean;
  create_supported: boolean;
  // Register only: the restore preflight (getUploadedBackupPreflight
  // otherwise).
  preflight?: RestorePreflight;
  created_at: string;
}

// registerUploadedBackup keeps a finished upload on the server with a
// retention choice, and returns it with what the archive holds.
export async function registerUploadedBackup(
  uploadId: string,
  retention: UploadedBackupRetention,
  fileName: string,
): Promise<UploadedBackup> {
  const { data } = await apiClient.post<{ data: UploadedBackup }>(
    "/admin/uploaded-backups",
    { upload_id: uploadId, retention, file_name: fileName },
    { timeout: INSPECT_TIMEOUT_MS },
  );
  return data.data;
}

// getUploadedBackupPreflight checks a kept upload against this server
// (GH #1993).
export async function getUploadedBackupPreflight(id: string): Promise<RestorePreflight> {
  const { data } = await apiClient.get<{ data: RestorePreflight }>(`/admin/uploaded-backups/${id}/preflight`, {
    timeout: INSPECT_TIMEOUT_MS,
  });
  return data.data;
}

export async function getUploadedBackup(id: string): Promise<UploadedBackup> {
  const { data } = await apiClient.get<{ data: UploadedBackup }>(`/admin/uploaded-backups/${id}`);
  return data.data;
}

// restoreKeptUploadedBackup starts a restore of a kept upload (202) and polls
// the backup until the restore finishes. The archive stays on the server
// unless it was uploaded with delete_after_restore and the restore succeeded.
export async function restoreKeptUploadedBackup(
  id: string,
  targetUsername: string,
  components: string[],
  opts?: UploadedRestoreOptions,
  onProgress?: (p: RestoreProgress) => void,
): Promise<UploadedBackupRestoreResult> {
  await apiClient.post(`/admin/uploaded-backups/${id}/restore`, {
    target_username: targetUsername,
    components,
    ...uploadedRestoreBody(opts),
  });
  const deadline = Date.now() + 65 * 60 * 1000; // matches the server's 60-min cap
  for (;;) {
    await new Promise((r) => setTimeout(r, 2500));
    let b: UploadedBackup | null = null;
    try {
      b = await getUploadedBackup(id);
    } catch {
      // transient poll error — keep trying until the deadline
    }
    if (b?.restore_progress) onProgress?.(b.restore_progress);
    if (b?.restore_status === "done") {
      return { status: "ok", applied: b.restore_result?.applied, warnings: b.restore_result?.warnings };
    }
    if (b?.restore_status === "failed") {
      throw new Error(b.restore_result?.error || "restore_failed");
    }
    if (Date.now() > deadline) throw new Error("restore_timeout");
  }
}

// === GH #1408 phase 2: restore from an uploaded full-server container ===

export interface FullContainerUserStatus {
  username: string;
  exists: boolean;
}

export interface FullContainerInfo {
  run_id: string;
  users: string[];
  has_system: boolean;
  // GH #1408 slice 2: per-user existence + whether the server can create the
  // missing ones (Packages wired). Older panels omit these.
  user_status?: FullContainerUserStatus[];
  create_supported?: boolean;
}

export async function inspectFullServerContainer(
  uploadId: string,
): Promise<FullContainerInfo> {
  const { data } = await apiClient.post<FullContainerInfo>(
    "/admin/system/full-restore-upload/inspect",
    { upload_id: uploadId },
  );
  return data;
}

export interface FullRestoreResult {
  status: string;
  packed?: string[]; // "<user>: restored N item(s)" or "<user>: <error>"
  skipped?: string[];
  error?: string;
}

// applyFullServerRestore kicks off the (detached) container restore and polls
// its status until it seals.
export async function applyFullServerRestore(
  uploadId: string,
  usernames: string[],
  includeSystem: boolean,
  // GH #1408 slice 2: create the container's missing users before restoring
  // (non-admin bundles only), optionally onto a chosen package.
  opts?: { createMissing?: boolean; packageId?: string | null },
): Promise<FullRestoreResult> {
  await apiClient.post("/admin/system/full-restore-upload/apply", {
    upload_id: uploadId,
    usernames,
    include_system: includeSystem,
    create_missing: opts?.createMissing ?? false,
    package_id: opts?.packageId ?? null,
  });
  const deadline = Date.now() + 65 * 60 * 1000;
  for (;;) {
    await new Promise((r) => setTimeout(r, 3000));
    let s: FullRestoreResult | null = null;
    try {
      const { data } = await apiClient.get<FullRestoreResult>(
        "/admin/system/full-restore-upload/status",
        { params: { upload_id: uploadId } },
      );
      s = data;
    } catch {
      // transient — keep polling
    }
    if (s?.status === "done") return s;
    if (s?.status === "failed") throw new Error(s.error || "restore_failed");
    if (Date.now() > deadline) throw new Error("restore_timeout");
  }
}

// === PHP Settings API ===

export interface DomainPHPSettings {
  php_pool_id?: string | null;
  php_version?: string | null;
  php_memory_limit?: string | null;
  php_upload_max_filesize?: string | null;
  php_post_max_size?: string | null;
  php_max_input_vars?: number | null;
  php_max_execution_time?: number | null;
  php_max_input_time?: number | null;
}

export interface UpdateDomainPHPSettingsRequest {
  php_memory_limit?: string | null;
  php_upload_max_filesize?: string | null;
  php_post_max_size?: string | null;
  php_max_input_vars?: number | null;
  php_max_execution_time?: number | null;
  php_max_input_time?: number | null;
}

/**
 * Fetch PHP settings for a specific domain
 */
export async function getDomainPHPSettings(
  domainId: string,
): Promise<DomainPHPSettings> {
  const resp = await apiClient.get<DomainPHPSettings>(
    `/domains/${domainId}/php-settings`,
  );
  return resp.data;
}

/**
 * Update PHP settings for a specific domain
 */
export async function updateDomainPHPSettings(
  domainId: string,
  settings: UpdateDomainPHPSettingsRequest,
): Promise<void> {
  await apiClient.patch(`/domains/${domainId}/php-settings`, settings);
}

// === SSH Keys API ===

export interface SSHKey {
  id: string;
  name: string;
  fingerprint: string;
  created_at: string;
}

export interface SSHKeyListResponse {
  items: SSHKey[];
}

/**
 * List the user's SSH keys
 */
export async function listSSHKeys(): Promise<SSHKeyListResponse> {
  const resp = await apiClient.get<SSHKeyListResponse>("/ssh-keys");
  return resp.data;
}

/**
 * Create a new SSH key for the user
 */
export async function createSSHKey(body: {
  name: string;
  public_key: string;
}): Promise<SSHKey> {
  const resp = await apiClient.post<SSHKey>("/ssh-keys", body);
  return resp.data;
}

/**
 * Delete an SSH key by ID
 */
export async function deleteSSHKey(id: string): Promise<void> {
  await apiClient.delete(`/ssh-keys/${id}`);
}

// --- FTP/SFTP subaccounts (GH #1053) ---

export interface FtpAccount {
  id: string;
  user_id: string;
  username: string;
  home_path: string;
  ftp_access: boolean;
  sftp_access: boolean;
  // GH #1146: WebDAV access (the 3rd protocol). Served at <origin>/dav/.
  webdav_access: boolean;
  is_enabled: boolean;
  // GH #1145: true = separate-uid jailed (kernel-isolated); false/absent =
  // legacy shared-access alias.
  isolated?: boolean;
  quota_mb?: number;
  created_at?: string;
  updated_at?: string;
}

export interface FtpAccountListResponse {
  data: FtpAccount[];
  total: number;
}

export async function listFtpAccounts(): Promise<FtpAccountListResponse> {
  const resp = await apiClient.get<FtpAccountListResponse>("/me/ftp-accounts");
  return resp.data;
}

export async function createFtpAccount(body: {
  label: string;
  home_path: string;
  password: string;
  ftp_access: boolean;
  sftp_access?: boolean;
  webdav_access?: boolean;
  isolated?: boolean;
  quota_mb?: number;
}): Promise<FtpAccount> {
  const resp = await apiClient.post<FtpAccount>("/me/ftp-accounts", body);
  return resp.data;
}

export async function updateFtpAccount(
  id: string,
  body: { ftp_access?: boolean; sftp_access?: boolean; webdav_access?: boolean; is_enabled?: boolean },
): Promise<FtpAccount> {
  const resp = await apiClient.patch<FtpAccount>(`/me/ftp-accounts/${id}`, body);
  return resp.data;
}

export async function resetFtpAccountPassword(id: string, password: string): Promise<void> {
  await apiClient.post(`/me/ftp-accounts/${id}/password`, { password });
}

export async function deleteFtpAccount(id: string): Promise<void> {
  await apiClient.delete(`/me/ftp-accounts/${id}`);
}

export interface SSHConnection {
  host: string;
  port: number;
  username: string;
  command: string;
}

/**
 * Fetch the caller's SSH connection details (host, port, username, command).
 * Returns 409 with error "no_linux_account" for accounts without a Linux user
 * (e.g., admins) — callers should treat that as "SSH not applicable".
 */
export async function getSSHConnection(): Promise<SSHConnection> {
  const resp = await apiClient.get<SSHConnection>("/me/ssh-connection");
  return resp.data;
}

// === SSH TCP forwarding opt-in (GH #1229) ===
// Off by default keeps the JAB-352 lockdown; opting a user in gives them
// loopback-only forwarding (enough for VS Code Remote-SSH). Admin-only to flip;
// a tenant can read their own status. ssh_enabled reflects the package grant —
// the toggle is moot for a user with no SSH shell.
export interface SSHForwardingStatus {
  ssh_forwarding_enabled: boolean;
  ssh_enabled: boolean;
}

/** The caller's own SSH-forwarding status (read-only for tenants). */
export async function getMySSHForwarding(): Promise<SSHForwardingStatus> {
  const resp = await apiClient.get<SSHForwardingStatus>("/me/ssh-forwarding");
  return resp.data;
}

/** Admin: read a user's SSH-forwarding status. */
export async function getUserSSHForwarding(userId: string): Promise<SSHForwardingStatus> {
  const resp = await apiClient.get<SSHForwardingStatus>(`/admin/users/${userId}/ssh-forwarding`);
  return resp.data;
}

/** Admin: enable/disable a user's SSH forwarding. Returns the new status. */
export async function setUserSSHForwarding(
  userId: string,
  enabled: boolean,
): Promise<SSHForwardingStatus> {
  const resp = await apiClient.post<SSHForwardingStatus>(
    `/admin/users/${userId}/ssh-forwarding`,
    { enabled },
  );
  return resp.data;
}

// === Cron Jobs API ===

export interface CronJob {
  id: string;
  user_id: string;
  name: string;
  command: string;
  schedule: string;
  enabled: boolean;
  /** Read-only: the job runs as root via a system-scoped systemd timer (created by an admin). */
  run_as_root: boolean;
  last_run_at: string | null;
  last_exit_code: number | null;
  last_error: string | null;
  created_at: string;
  updated_at: string;
}

export interface CronJobListResponse {
  items: CronJob[];
}

export interface CronRunNowResponse {
  exit_code: number;
  stdout: string;
  stderr: string;
  /** Combined stdout+stderr of a run that went through the job's unit (GH #2122). */
  output?: string;
  /** The run outlived Run now's wait and keeps running in the background (HTTP 202). */
  running?: boolean;
}

export interface CronLogResponse {
  log: string;
  lines: number;
}

/**
 * List the user's cron jobs
 */
export async function listCronJobs(): Promise<CronJobListResponse> {
  const resp = await apiClient.get<CronJobListResponse>("/cron");
  return resp.data;
}

export interface AdminCronJob extends CronJob {
  username: string;
}
export interface AdminCronJobListResponse {
  items: AdminCronJob[];
}
/**
 * Admin: list every cron job on the system. Username is denormalised
 * server-side so the table can show the owner without an N+1 fetch.
 * Requires claims.IsAdmin; 403 otherwise.
 */
export async function listAdminCronJobs(): Promise<AdminCronJobListResponse> {
  const resp = await apiClient.get<AdminCronJobListResponse>("/admin/cron");
  return resp.data;
}

/** One row of Admin → Cron Jobs → System jobs (GH #1686). */
export interface AdminSystemJob {
  id: string;
  kind: "timer" | "backup_schedule";
  label: string;
  description: string;
  category: string;
  /** Short text, or a cron expression when schedule_format is "cron". */
  schedule: string;
  schedule_format: "text" | "cron";
  status: "running" | "scheduled" | "disabled";
  /** "" when results are tracked elsewhere (backup schedules). */
  last_result: "success" | "failed" | "never" | "running" | "";
  last_run_at: string | null;
  next_run_at: string | null;
  can_run_now: boolean;
  has_log: boolean;
  managed_by?: "updates" | "backups";
}

export interface AdminSystemJobListResponse {
  data: AdminSystemJob[];
  total: number;
}

/** Admin: the scheduled jobs Jabali installs, plus server-wide backup schedules. */
export async function listAdminSystemJobs(): Promise<AdminSystemJobListResponse> {
  const resp = await apiClient.get<AdminSystemJobListResponse>("/admin/system-jobs");
  return resp.data;
}

/** Admin: start a system job now. 409 when it is already running. */
export async function runAdminSystemJob(id: string): Promise<void> {
  await apiClient.post(`/admin/system-jobs/${encodeURIComponent(id)}/run`);
}

/** Admin: a system job's recent journal lines. */
export async function getAdminSystemJobLog(id: string, lines?: number): Promise<CronLogResponse> {
  const resp = await apiClient.get<CronLogResponse>(`/admin/system-jobs/${encodeURIComponent(id)}/log`, {
    params: lines ? { lines } : undefined,
  });
  return resp.data;
}

/**
 * Create a new cron job
 */
export async function createCronJob(body: {
  name: string;
  command: string;
  schedule: string;
  enabled?: boolean;
  /** Admin-only override: create the cron job under a different tenant's UserID. Ignored when caller is not admin. */
  user_id?: string;
  /** Admin-only: when true, the cron runs as root via a system-scoped systemd timer. Ignored for tenants. */
  run_as_root?: boolean;
}): Promise<CronJob> {
  const resp = await apiClient.post<CronJob>("/cron", body);
  return resp.data;
}

/**
 * Get a single cron job
 */
export async function getCronJob(id: string): Promise<CronJob> {
  const resp = await apiClient.get<CronJob>(`/cron/${id}`);
  return resp.data;
}

/**
 * Update a cron job
 */
export async function updateCronJob(
  id: string,
  body: {
    name?: string;
    command?: string;
    schedule?: string;
    enabled?: boolean;
  },
): Promise<CronJob> {
  const resp = await apiClient.patch<CronJob>(`/cron/${id}`, body);
  return resp.data;
}

/**
 * Delete a cron job
 */
export async function deleteCronJob(id: string): Promise<void> {
  await apiClient.delete(`/cron/${id}`);
}

/**
 * Run a cron job immediately. Waits about 20 s; a job still running then keeps
 * running in the background (`running`). 409 `already_running` when a run of
 * the job is already under way.
 */
export async function runCronJobNow(id: string): Promise<CronRunNowResponse> {
  const resp = await apiClient.post<CronRunNowResponse>(`/cron/${id}/run-now`);
  return resp.data;
}

/**
 * Get the log for a cron job
 */
export async function getCronJobLog(
  id: string,
  lines?: number,
): Promise<CronLogResponse> {
  const url = lines ? `/cron/${id}/log?lines=${lines}` : `/cron/${id}/log`;
  const resp = await apiClient.get<CronLogResponse>(url);
  return resp.data;
}
