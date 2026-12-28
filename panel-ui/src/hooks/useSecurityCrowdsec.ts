// useSecurityCrowdsec — TanStack Query hooks for the M26 CrowdSec
// admin endpoints. Wire contract per panel-api/internal/api/security_
// crowdsec.go (verified against handler — see memory
// `feedback_verify_wire_contract`).
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "../apiClient";

export type CrowdsecStatus = {
  running: boolean;
  lapi_reachable: boolean;
  version?: string;
  hostname?: string;
  os_pretty?: string;
  started_at?: string;
  machine_id?: string;
  last_heartbeat?: string;
  capi_reachable?: boolean;
  config_valid?: boolean;
  config_valid_detail?: string;
  bouncer_count?: number;
};

export type CrowdsecDecision = {
  id: number;
  ip: string;
  duration: string;
  reason: string;
  scenario: string;
  until: string;
};

export type CrowdsecBouncer = {
  name: string;
  type: string;
  revoked: boolean;
  last_pull: string;
};

export type CrowdsecMetrics = {
  parsed: number;
  unparsed: number;
  buckets: number;
  decisions_active: number;
  alerts_total: number;
};

export type CrowdsecHubItem = {
  name: string;
  type: string;
  installed: boolean;
  enabled: boolean;
};

export type CrowdsecScope = "ip" | "range" | "country" | "as";

const BASE = "/admin/security/crowdsec";

// Verbs that rewrite crowdsec config and reload it get up to 120s on the
// server (GH #2982); axios defaults to 60s, so allow a little longer.
const RELOAD_TIMEOUT_MS = 130_000;

export function useCrowdsecStatus() {
  return useQuery({
    queryKey: ["security", "crowdsec", "status"],
    queryFn: async () => {
      const { data } = await apiClient.get<CrowdsecStatus>(`${BASE}/status`);
      return data;
    },
    refetchInterval: 30_000,
  });
}

export function useCrowdsecMetrics() {
  return useQuery({
    queryKey: ["security", "crowdsec", "metrics"],
    queryFn: async () => {
      const { data } = await apiClient.get<CrowdsecMetrics>(`${BASE}/metrics`);
      return data;
    },
    refetchInterval: 30_000,
  });
}

export function useCrowdsecDecisions(scope?: CrowdsecScope) {
  return useQuery({
    queryKey: ["security", "crowdsec", "decisions", scope ?? "all"],
    queryFn: async () => {
      const params = scope ? { scope } : undefined;
      const { data } = await apiClient.get<{ decisions: CrowdsecDecision[] }>(
        `${BASE}/decisions`,
        { params },
      );
      return data.decisions ?? [];
    },
  });
}

export function useCrowdsecBouncers() {
  return useQuery({
    queryKey: ["security", "crowdsec", "bouncers"],
    queryFn: async () => {
      const { data } = await apiClient.get<{ bouncers: CrowdsecBouncer[] }>(
        `${BASE}/bouncers`,
      );
      return data.bouncers ?? [];
    },
  });
}

export type CrowdsecBlocklist = {
  name: string;
  count: number;
  latest_end: string;
};

export function useRefreshCrowdsecBlocklists() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async () => {
      const { data } = await apiClient.post<{
        blocklists: CrowdsecBlocklist[];
        total: number;
      }>(`${BASE}/blocklists/refresh`);
      return data;
    },
    onSuccess: (data) => {
      qc.setQueryData(["security", "crowdsec", "blocklists"], data);
    },
  });
}

export function useCrowdsecBlocklists() {
  return useQuery({
    queryKey: ["security", "crowdsec", "blocklists"],
    queryFn: async () => {
      const { data } = await apiClient.get<{
        blocklists: CrowdsecBlocklist[];
        total: number;
      }>(`${BASE}/blocklists`);
      return data;
    },
    // Server-side snapshot refreshes every 5 minutes. Match that here
    // so we don't pound the agent on every tab switch / window focus,
    // but still pick up new data without operator interaction.
    staleTime: 5 * 60_000,
    refetchInterval: 5 * 60_000,
    refetchOnWindowFocus: false,
  });
}

export function useCrowdsecHub() {
  return useQuery({
    queryKey: ["security", "crowdsec", "hub"],
    queryFn: async () => {
      const { data } = await apiClient.get<{ items: CrowdsecHubItem[] }>(
        `${BASE}/hub`,
      );
      return data.items ?? [];
    },
  });
}

export type HubMutateInput = {
  type: string;
  name: string;
  force?: boolean;
};

export function useInstallCrowdsecHubItem() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: HubMutateInput) => {
      const { data } = await apiClient.post(`${BASE}/hub/install`, input, {
        timeout: RELOAD_TIMEOUT_MS,
      });
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "hub"] });
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "scenarios"] });
    },
    onError: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "hub"] });
    },
  });
}

export function useRemoveCrowdsecHubItem() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: { type: string; name: string }) => {
      const { data } = await apiClient.delete(`${BASE}/hub`, {
        params: { type: input.type, name: input.name },
        timeout: RELOAD_TIMEOUT_MS,
      });
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "hub"] });
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "scenarios"] });
    },
    onError: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "hub"] });
    },
  });
}

export type AddCrowdsecDecisionInput = {
  scope: CrowdsecScope;
  value: string;
  duration: string;
  reason: string;
};

export function useAddCrowdsecDecision() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: AddCrowdsecDecisionInput) => {
      const { data } = await apiClient.post<{ id: number }>(
        `${BASE}/decisions`,
        input,
      );
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "decisions"] });
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "metrics"] });
    },
  });
}

export function useDeleteCrowdsecDecision() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: number) => {
      await apiClient.delete(`${BASE}/decisions/${id}`);
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "decisions"] });
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "metrics"] });
    },
  });
}

// AppSec geoblock — server-wide country allow/deny list applied by
// CrowdSec's AppSec engine (L7, pre-evaluation hook). Server-side
// authoritative state lives in server_settings; the agent mirrors it
// into /etc/crowdsec/appsec-rules/jabali-geoblock.yaml on every set.
export type AppSecGeoblockMode = "off" | "allow" | "deny";

export type AppSecGeoblock = {
  mode: AppSecGeoblockMode;
  countries: string[];
};

export function useAppSecGeoblock() {
  return useQuery({
    queryKey: ["security", "crowdsec", "appsec", "geoblock"],
    queryFn: async () => {
      const { data } = await apiClient.get<AppSecGeoblock>(`${BASE}/appsec/geoblock`);
      return data;
    },
  });
}

export function useUpdateAppSecGeoblock() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: AppSecGeoblock) => {
      const { data } = await apiClient.put<AppSecGeoblock>(
        `${BASE}/appsec/geoblock`,
        input,
        { timeout: RELOAD_TIMEOUT_MS },
      );
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "appsec", "geoblock"] });
    },
    // A failed save changed nothing: re-read the server state, not the value the form holds.
    onError: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "appsec", "geoblock"] });
    },
  });
}

// AppSec bot detection (CrowdSec 1.8) — server-wide challenge mode. Tenant-
// facing: suspected bots get a self-contained JS / proof-of-work interstitial
// before reaching any hosted site. server_settings is truth; the agent
// composes the upstream appsec-bot-challenge configs into the AppSec
// acquisition and restarts crowdsec. Needs CrowdSec engine >= 1.8 + bouncer
// >= 1.2.2 (the agent version-gates and returns a 400 otherwise).
export type AppSecBotDetectionMode = "off" | "balanced" | "permissive";
export type AppSecBotDetectionScope = "all" | "selected";

export type AppSecBotDetection = {
  mode: AppSecBotDetectionMode;
  // "all" = challenge every site (carve exceptions per-domain); "selected" =
  // challenge only domains flagged bot_challenge_include. Absent on an older
  // panel-api → treated as "all".
  scope?: AppSecBotDetectionScope;
};

export function useAppSecBotDetection() {
  return useQuery({
    queryKey: ["security", "crowdsec", "appsec", "bot-detection"],
    queryFn: async () => {
      const { data } = await apiClient.get<AppSecBotDetection>(
        `${BASE}/appsec/bot-detection`,
      );
      return data;
    },
  });
}

export function useUpdateAppSecBotDetection() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: AppSecBotDetection) => {
      const { data } = await apiClient.put<AppSecBotDetection>(
        `${BASE}/appsec/bot-detection`,
        input,
        { timeout: RELOAD_TIMEOUT_MS },
      );
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({
        queryKey: ["security", "crowdsec", "appsec", "bot-detection"],
      });
    },
    onError: () => {
      qc.invalidateQueries({
        queryKey: ["security", "crowdsec", "appsec", "bot-detection"],
      });
    },
  });
}

// Country ban exemption (ADR-0166) — selected countries are never blocked
// from any CrowdSec decision source (scenario bans, AppSec inband, CAPI/
// console blocklists, captchas). server_settings is truth; the agent renders
// the s02-enrich GeoIP whitelist and a background sync seeds the
// jabali-country-allowlist LAPI AllowList with per-country CIDR sets
// (derived from the local MaxMind mmdb, ipdeny fallback) plus the
// operator's supplemental extra_cidrs.
export type CountryExemption = {
  countries: string[];
  extra_cidrs: string[];
};

export function useCountryExemption() {
  return useQuery({
    queryKey: ["security", "crowdsec", "country-exemption"],
    queryFn: async () => {
      const { data } = await apiClient.get<CountryExemption>(`${BASE}/country-exemption`);
      return data;
    },
  });
}

export function useUpdateCountryExemption() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: CountryExemption) => {
      const { data } = await apiClient.put<CountryExemption>(
        `${BASE}/country-exemption`,
        input,
        { timeout: RELOAD_TIMEOUT_MS },
      );
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "country-exemption"] });
    },
    onError: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "country-exemption"] });
    },
  });
}

// Force a CIDR re-sync (re-derives the mmdb zone snapshots server-side).
export function useSyncCountryExemption() {
  return useMutation({
    mutationFn: async () => {
      await apiClient.post(`${BASE}/country-exemption/sync`);
    },
  });
}

// Allowlists (ADR-0061) — server-wide IP/CIDR never-ban list. Single
// allowlist named "jabali-admin-allowlist" lives in LAPI; jabali shells
// to cscli via the agent. LAPI is truth (not jabali DB).
export type CrowdsecAllowlistEntry = {
  value: string;
  reason: string;
  created_at: string;
};

export function useCrowdsecAllowlists() {
  return useQuery({
    queryKey: ["security", "crowdsec", "allowlists"],
    queryFn: async () => {
      const { data } = await apiClient.get<{ items: CrowdsecAllowlistEntry[] }>(
        `${BASE}/allowlists`,
      );
      return data.items ?? [];
    },
  });
}

export type AddCrowdsecAllowlistInput = {
  value: string;
  reason: string;
};

export function useAddCrowdsecAllowlist() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: AddCrowdsecAllowlistInput) => {
      const { data } = await apiClient.post<{ value: string }>(
        `${BASE}/allowlists`,
        input,
      );
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "allowlists"] });
    },
  });
}

export function useRemoveCrowdsecAllowlist() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (value: string) => {
      await apiClient.delete(`${BASE}/allowlists`, {
        params: { value },
      });
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "allowlists"] });
    },
  });
}

// Alerts (M27 step 3) — read-only. Alerts = scenario fires; decisions =
// active enforcement. Upstream caps the list at 100 entries/24h server-side.
export type CrowdsecAlert = {
  id: number;
  scenario: string;
  source_ip: string;
  source_scope: string;
  source_value: string;
  events_count: number;
  decisions_count: number;
  started_at: string;
  stopped_at: string;
  machine_id: string;
};

export function useCrowdsecAlerts() {
  return useQuery({
    queryKey: ["security", "crowdsec", "alerts"],
    queryFn: async () => {
      const { data } = await apiClient.get<{ items: CrowdsecAlert[] }>(
        `${BASE}/alerts`,
      );
      return data.items ?? [];
    },
    refetchInterval: 60_000,
  });
}

// Alert detail shape is deliberately loose — cscli inspect returns a rich
// tree (meta + events + decisions + source) that the UI renders via
// nested tables. Keep as `unknown` and let the component narrow.
export function useCrowdsecAlert(id: number | null) {
  return useQuery({
    queryKey: ["security", "crowdsec", "alerts", id],
    enabled: id !== null && id > 0,
    queryFn: async () => {
      const { data } = await apiClient.get<{ alert: unknown }>(
        `${BASE}/alerts/${id}`,
      );
      return data.alert;
    },
  });
}

// Captcha remediation (M27 step 5). Server-settings DB is truth for the
// toggle + creds; agent rewrites bouncer conf on every Save. Secret is
// write-only (never returned by GET).
export type CrowdsecCaptchaProvider = "" | "hcaptcha" | "recaptcha" | "turnstile";

export type CrowdsecCaptchaConfig = {
  enabled: boolean;
  provider: CrowdsecCaptchaProvider;
  site_key: string;
};

export type UpdateCrowdsecCaptchaInput = CrowdsecCaptchaConfig & {
  secret_key: string; // empty string = don't change
};

export function useCrowdsecCaptcha() {
  return useQuery({
    queryKey: ["security", "crowdsec", "captcha"],
    queryFn: async () => {
      const { data } = await apiClient.get<CrowdsecCaptchaConfig>(`${BASE}/captcha`);
      return data;
    },
  });
}

export function useUpdateCrowdsecCaptcha() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: UpdateCrowdsecCaptchaInput) => {
      const { data } = await apiClient.put<CrowdsecCaptchaConfig>(`${BASE}/captcha`, input);
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "captcha"] });
    },
  });
}

// Per-scenario remediation override (M27 step 6, ADR-0063). Rewrites
// the jabali marker-bounded block in /etc/crowdsec/profiles.yaml.
// captcha_enabled from server_settings (Step 5) gates the captcha option.
export type CrowdsecScenarioItem = {
  name: string;
  description: string;
};

export type CrowdsecProfileOverride = {
  scenario: string;
  action: "captcha" | "off";
};

export type CrowdsecProfilesView = {
  scenarios: CrowdsecScenarioItem[];
  overrides: CrowdsecProfileOverride[];
  captcha_enabled: boolean;
};

export function useCrowdsecProfiles() {
  return useQuery({
    queryKey: ["security", "crowdsec", "profiles"],
    queryFn: async () => {
      const { data } = await apiClient.get<CrowdsecProfilesView>(`${BASE}/profiles`);
      return data;
    },
  });
}

export function useUpdateCrowdsecProfiles() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (overrides: CrowdsecProfileOverride[]) => {
      const { data } = await apiClient.put<{ overrides: CrowdsecProfileOverride[] }>(
        `${BASE}/profiles`,
        { overrides },
        { timeout: RELOAD_TIMEOUT_MS },
      );
      return data;
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "profiles"] });
    },
    onError: () => {
      qc.invalidateQueries({ queryKey: ["security", "crowdsec", "profiles"] });
    },
  });
}

// GH #1649 — AppSec false-positive triage + operator CRS exclusions. Wire
// contract per panel-api/internal/api/security_appsec_exclusions.go.

export type AppSecInfraRule = { id: string; note: string };

/** Every recent block that shares one rule list, host and URI. */
export type AppSecBlockPattern = {
  rule_ids: string[];
  /** The rules that scored — the ones an exclusion can target. */
  detections: string[];
  /** Rules that scored but that an exclusion cannot target (not CRS). */
  other: AppSecInfraRule[];
  /** CRS rules that ride along on every block; never the one to exclude. */
  infra: AppSecInfraRule[];
  host: string;
  uri: string;
  count: number;
  distinct_ips: number;
  first_at: string;
  last_at: string;
};

export type AppSecInlineBlockGroup = {
  source_ip: string;
  count: number;
  last_at: string;
  last_scores: string;
};

export type AppSecEvents = {
  patterns: AppSecBlockPattern[];
  inline_blocks: AppSecInlineBlockGroup[];
  alerts_scanned: number;
  events_count: number;
  inline_count: number;
  limit: number;
};

export const APPSEC_EVENTS_LIMITS = [10, 25, 50] as const;

/**
 * Recent AppSec blocks. The agent inspects each alert, so this is slow: it
 * only runs when `enabled` (an explicit Load), never on mount.
 */
export function useAppSecEvents(limit: number, enabled: boolean) {
  return useQuery({
    queryKey: ["security", "crowdsec", "appsec", "events", limit],
    enabled,
    staleTime: 60_000,
    retry: false,
    queryFn: async () => {
      const { data } = await apiClient.get<AppSecEvents>(`${BASE}/appsec/events`, {
        params: { limit },
        // The server allows the agent 90s; axios defaults to 60s.
        timeout: 100_000,
      });
      return data;
    },
  });
}

export type AppSecExclusion = {
  id: string;
  host: string;
  uri_prefix: string;
  rule_id: string;
  note: string;
  /** Rule dropped only for POSTs carrying a WordPress login cookie. */
  wp_login_only: boolean;
  user_agent: string;
  ua_match: string;
  arg_name: string;
  arg_prefix: string;
  expires_at: string | null;
  created_at: string;
  updated_at: string;
  /** Set on a row the panel manages for an app install: Flarum (GH #1650),
   * Nextcloud (Discussion #1032). managed_app names the app. */
  managed_install_id?: string;
  managed_app?: string;
};

export type AppSecApplyResult = {
  changed?: boolean;
  reloaded?: boolean;
  skipped?: string;
  /** Rule names no installed AppSec rule has: those exclusions do nothing yet. */
  unknown_rules?: string[];
};

export type AddAppSecExclusionInput = {
  host: string;
  uri_prefix: string;
  rule_id: string;
  note: string;
  wp_login_only: boolean;
  user_agent: string;
  ua_match: string;
  arg_name: string;
  arg_prefix: string;
  expires_at?: string | null;
};

const APPSEC_EXCLUSIONS_KEY = ["security", "crowdsec", "appsec", "exclusions"];

// An add or remove applies to the WAF at once. When that fails the server
// undoes the change and applies again, which can take two crowdsec reloads.
const APPSEC_EXCLUSION_WRITE_TIMEOUT = 130_000;

export function useAppSecExclusions() {
  return useQuery({
    queryKey: APPSEC_EXCLUSIONS_KEY,
    queryFn: async () => {
      const { data } = await apiClient.get<{ data: AppSecExclusion[]; total: number }>(
        `${BASE}/appsec/exclusions`,
      );
      return data.data ?? [];
    },
  });
}

export function useAddAppSecExclusion() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (input: AddAppSecExclusionInput) => {
      // warning: the login gate cannot protect this rule family (942/932/933/934).
      const { data } = await apiClient.post<{ exclusion: AppSecExclusion; apply: AppSecApplyResult; warning?: string }>(
        `${BASE}/appsec/exclusions`,
        input,
        { timeout: APPSEC_EXCLUSION_WRITE_TIMEOUT },
      );
      return data;
    },
    // Settled, not success: a failed apply is undone server-side, and the
    // list must show what is stored either way.
    onSettled: () => {
      qc.invalidateQueries({ queryKey: APPSEC_EXCLUSIONS_KEY });
    },
  });
}

export function useRemoveAppSecExclusion() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => {
      const { data } = await apiClient.delete<{ status: string; apply: AppSecApplyResult }>(
        `${BASE}/appsec/exclusions/${encodeURIComponent(id)}`,
        { timeout: APPSEC_EXCLUSION_WRITE_TIMEOUT },
      );
      return data;
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: APPSEC_EXCLUSIONS_KEY });
    },
  });
}
