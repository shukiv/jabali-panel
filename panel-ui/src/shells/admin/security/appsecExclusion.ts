// appsecExclusion — GH #1649. Turns a recent WAF block into the starting
// values of an operator CRS exclusion. The server validates every field
// (appseccfg.ValidateExclusion); these helpers only make the prefill match
// what it accepts, and the client rules catch the obvious mistakes early.
import type { AppSecBlockPattern } from "../../../hooks/useSecurityCrowdsec";

export type ExclusionFormValues = {
  host: string;
  uri_prefix: string;
  rule_id: string;
  note: string;
  /** Only POSTs with a WordPress login cookie; unset in a prefill. */
  wp_login_only?: boolean;
  user_agent?: string;
  ua_match?: string;
  arg_name?: string;
  arg_prefix?: string;
  expires_at?: import("dayjs").Dayjs | null;
};

export type ExclusionPrefill = ExclusionFormValues & {
  /** The rules that scored on the block. Empty for a blank form. */
  ruleOptions: string[];
};

export const EMPTY_PREFILL: ExclusionPrefill = {
  host: "",
  uri_prefix: "",
  rule_id: "",
  note: "",
  ruleOptions: [],
};

/** What ValidateExclusion accepts for a host: [a-z0-9.-], at most 253. */
export const EXCLUSION_HOST_RE = /^[a-z0-9.-]{1,253}$/i;
/**
 * A control character (C0, DEL, C1) or U+2028/U+2029. YAML ends a line at
 * \n, \r, U+0085, U+2028 and U+2029, so any of them would end a comment or a
 * scalar in the AppSec config.
 */
const isLineBreakOrControl = (ch: string): boolean => {
  const c = ch.codePointAt(0) ?? 0;
  return c <= 0x1f || (c >= 0x7f && c <= 0x9f) || c === 0x2028 || c === 0x2029;
};

/** A quote, backslash, line break or control character would break the SecRule literal or the AppSec config. */
export const exclusionPathForbidden = (s: string): boolean =>
  /["\\]/.test(s) || [...s].some(isLineBreakOrControl);
/** A quote, line break or control character would break the SecRule literal or the AppSec config. */
export const exclusionNoteForbidden = (s: string): boolean =>
  s.includes('"') || [...s].some(isLineBreakOrControl);

/** Server-compatible AppSec query argument name check. */
export const exclusionArgNameInvalid = (s: string): boolean =>
  s.length > 64 || !/^[a-z0-9]+(?:_[a-z0-9]+)*$/.test(s);

/** Server-compatible query argument value prefix check. */
export const exclusionArgPrefixForbidden = (s: string, argName = ""): boolean =>
  s.length > 256 || !/^[\x21-\x7e]+$/.test(s) || /["\\]/.test(s) || s.includes("%{") ||
  s.split("/").includes("..") || (argName === "rest_route" && !s.startsWith("/"));

/** Server-compatible User-Agent condition check. */
export const exclusionUserAgentForbidden = (s: string): boolean =>
  s.length < 3 || s.length > 128 || !/^[\x20-\x7e]+$/.test(s) || /["\\]/.test(s) || s.includes("%{");
/**
 * A CRS rule id, or the name of a CrowdSec virtual patch or generic AppSec
 * rule (appseccfg.ValidateExclusion), at most EXCLUSION_RULE_MAX characters.
 */
export const EXCLUSION_RULE_RE =
  /^(?:[1-9][0-9]{0,7}|crowdsecurity\/(?:vpatch|generic)-[A-Za-z0-9._-]+)$/;
export const EXCLUSION_RULE_MAX = 128;

/**
 * CRS families the WordPress login gate must not be trusted with: command
 * execution (932), PHP injection (933), generic injection (934) and SQL
 * injection (942). The gate checks only a cookie's name, so a made-up
 * wordpress_logged_in_ cookie skips the rule (appseccfg.LoginGateWarning).
 */
const LOGIN_GATE_UNSAFE_RULE_RE = /^(?:932|933|934|942)\d{3}$/;

/** Whether a login-only exclusion of ruleId is one the server warns about. */
export const loginGateRisky = (ruleId: string | undefined, wpLoginOnly: boolean | undefined): boolean =>
  wpLoginOnly === true && LOGIN_GATE_UNSAFE_RULE_RE.test((ruleId ?? "").trim());

/**
 * The host a block was sent to, as an exclusion stores it: lowercase, with
 * no port and no trailing dot. The Host header can carry either.
 */
export function hostForExclusion(host: string): string {
  let h = host.trim().toLowerCase();
  // An IPv6 literal ([::1]:443) is not a name an exclusion can scope to;
  // leave it for the operator to replace rather than guess.
  if (!h.startsWith("[")) h = h.replace(/:\d+$/, "");
  return h.replace(/\.$/, "");
}

/**
 * The path of a blocked URI, without its query string or fragment. The
 * exclusion matches it as a prefix, so the exact path is the narrowest start.
 */
export function pathForExclusion(uri: string): string {
  const path = uri.trim().split(/[?#]/, 1)[0] ?? "";
  if (path === "") return "/";
  return path.startsWith("/") ? path : `/${path}`;
}

/** The form values for excluding the rule behind a block pattern. */
export function prefillFromPattern(p: AppSecBlockPattern): ExclusionPrefill {
  const host = hostForExclusion(p.host);
  const path = pathForExclusion(p.uri);
  return {
    host,
    uri_prefix: path,
    rule_id: p.detections[0] ?? "",
    note: `False positive: ${p.count} block(s) from ${p.distinct_ips} IP(s)`,
    ruleOptions: [...p.detections],
  };
}
