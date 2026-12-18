// Login page — driven by Ory Kratos browser self-service flow.
//
// On mount we call initLoginFlow() to get a fresh flow object (CSRF token
// + ui.nodes describing what inputs Kratos wants). We render those nodes
// generically, submit to flow.ui.action with the user-entered values, and
// either:
//   - {session} came back → login finished, navigate by role
//   - {flow} came back    → AAL2 step required (e.g. TOTP). Re-render.
//   - error               → surface the message, let user retry.
//
// Kratos does AAL2 by returning an updated flow whose nodes belong to a
// new group (usually "totp"). The renderer reads node.group and groups
// the form visually — each non-default group becomes its own submit
// button, matching the M5c behaviour the legacy panel had.
import { lazy, Suspense, useEffect, useState, type ReactNode } from "react";
import { useNavigate } from "react-router";
import {
  Alert,
  Button,
  Card,
  Divider,
  Form,
  Input,
  Space,
  Spin,
  Typography,
  theme,
} from "antd";
import { useQueryClient } from "@tanstack/react-query";

import { clearIdentity, getIdentity } from "../identity";
import type { MeUser } from "../auth/AuthContext";
import { useThemeMode } from "../theme/ThemeModeContext";
import { useTranslation } from "react-i18next";
import i18n from "../i18n";

// Post-M21 inline: authProvider.ts used to export this. It's a
// trivial two-branch map, not worth its own module now that no
// provider context depends on it.
const ADMIN_HOME = "/jabali-admin";
const USER_HOME = "/jabali-panel";
function homeForRole(isAdmin: boolean): string {
  return isAdmin ? ADMIN_HOME : USER_HOME;
}
import {
  csrfToken,
  flowMessages,
  getLoginFlow,
  initLoginFlow,
  logoutBrowser,
  renderableFields,
  SessionNotLinkedError,
  submitLoginFlow,
  type KratosFlow,
  type RenderableField,
} from "../kratos";
import {
  flowHasPasskeyLogin,
  flowHasWebauthn2faLogin,
  passkeyLoginFields,
  webauthn2faLoginFields,
  webauthnSupported,
  PasskeyWrongHostError,
} from "../webauthn";
import { logoURL, useBranding } from "../hooks/useBranding";
import { loginHostHint } from "./loginHostHint";

// JAB-159: demo-only quick-enter buttons. VITE_DEMO is a build-time
// constant, so a non-demo build dead-code-eliminates the import() and
// tree-shakes DemoQuickEnter out of the production bundle.
const DemoQuickEnter =
  import.meta.env.VITE_DEMO === "1"
    ? lazy(() => import("../components/DemoQuickEnter").then((m) => ({ default: m.DemoQuickEnter })))
    : null;

export const LoginPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const { token } = theme.useToken();
  const { mode } = useThemeMode();

  const [flow, setFlow] = useState<KratosFlow | null>(null);
  const [loadingFlow, setLoadingFlow] = useState(true);
  const [initError, setInitError] = useState<string | null>(null);
  const [passkeyBusy, setPasskeyBusy] = useState(false);
  // The browser holds a Kratos session with no panel account behind it
  // (SessionNotLinkedError): offer to sign out instead of a login form.
  const [notLinked, setNotLinked] = useState(false);
  const [signingOut, setSigningOut] = useState(false);

  // GH#177 / GH#1411: Kratos is same-origin — login cookies, CSRF tokens
  // and allowed return URLs are all bound to the panel hostname. Reaching
  // the panel over the raw server IP (or a stale FQDN after a rename)
  // can't complete the flow and surfaces a generic "could not reach
  // identity service" after a slow hang. The public /branding response
  // tells us the configured hostname, so we can warn precisely on a real
  // host mismatch and hand the operator a one-click link to the right
  // host — falling back to a bare-IP heuristic only when the hostname is
  // unknown. We never hide the form: IP access is the recovery path when
  // DNS is broken, and it works for an IP-only install.
  const {
    panelHostname,
    isLoading: brandingLoading,
    brandText,
    hasLogoLight,
    hasLogoDark,
  } = useBranding();
  // The operator's Branding (logo, brand text) shows here too; unset keeps Jabali's.
  const logoSrc =
    mode === "dark" ? logoURL("dark", hasLogoDark) : logoURL("light", hasLogoLight);
  const brandName = brandText.trim() || "Jabali Panel";
  const hostHint = loginHostHint({
    configuredHostname: panelHostname,
    brandingSettled: !brandingLoading,
    currentHostname: window.location.hostname,
    currentHref: window.location.href,
  });

  useEffect(() => {
    let cancelled = false;
    // Re-hydrate an existing flow when Kratos redirected here with
    // ?flow=<id> (aal2 escalation, refresh re-auth, etc.). Without
    // this, the SPA would mint a fresh aal1 flow and lose the
    // upgraded ui that Kratos prepared for us.
    const params = new URLSearchParams(window.location.search);
    const existingFlowId = params.get("flow");
    const fetcher = existingFlowId
      ? getLoginFlow(existingFlowId)
      : initLoginFlow();
    fetcher
      .then((f) => {
        if (cancelled) return;
        setFlow(f);
      })
      .catch((err) => {
        if (cancelled) return;
        if (err instanceof SessionNotLinkedError) {
          setNotLinked(true);
          return;
        }
        setInitError(t("login.flowError"));
      })
      .finally(() => {
        if (!cancelled) setLoadingFlow(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  // Surface a one-off error into the flow's messages so the renderer shows it
  // uniformly (used for both submit failures and the passkey ceremony).
  const showFlowError = (msg: string) => {
    setFlow((prev) =>
      prev
        ? {
            ...prev,
            ui: {
              ...prev.ui,
              messages: [...(prev.ui.messages ?? []), { id: 0, text: msg, type: "error" }],
            },
          }
        : prev,
    );
  };

  const onFinish = async (group: string, values: Record<string, unknown>) => {
    if (!flow) return;
    const body: Record<string, string> = {
      csrf_token: csrfToken(flow),
      method: group,
    };
    for (const [k, v] of Object.entries(values)) {
      body[k] = v == null ? "" : String(v);
    }
    const result = await submitLoginFlow(flow, body);
    if (result.kind === "success") {
      clearIdentity();
      const me = await getIdentity();
      // Prime the AuthContext ["whoami"] cache synchronously with the
      // fresh identity before navigating. Without this, clearIdentity's
      // queryClient.invalidateQueries only schedules an async refetch:
      // by the time the admin shell mounts and RequireAdmin evaluates
      // useAuth(), the query observer can still be holding the stale
      // pre-login null — and the guard bounces the just-logged-in user
      // right back to /login. E2E run 53 captured this as the
      // "admin lands on /jabali-admin after signing in" flake that
      // failed once then passed on retry. setQueryData is a synchronous
      // cache write that notifies observers in the same tick, so the
      // next render sees the authoritative user.
      const mePrimed: MeUser | null = me
        ? {
            id: me.id,
            email: me.email,
            isAdmin: me.isAdmin,
            username: me.username,
            fullName: me.fullName,
          }
        : null;
      qc.setQueryData<MeUser | null>(["whoami"], mePrimed);
      // Honour return_to set by /profile's refresh-flow escalation
      // (M20.1). MyProfile stashes the path in sessionStorage before
      // kicking the Kratos refresh-login flow because Kratos's own
      // return_to query is dropped on the path from
      // /self-service/login/browser → /login (it survives only on the
      // flow object's request_url, which is fragile across upgrades).
      // Read + clear once so a subsequent fresh login doesn't replay
      // a stale path. Same-origin guard blocks //evil.tld phishing.
      const stashed = sessionStorage.getItem("post_login_return_to");
      sessionStorage.removeItem("post_login_return_to");
      const safeReturn =
        stashed && stashed.startsWith("/") && !stashed.startsWith("//")
          ? stashed
          : null;
      navigate(safeReturn ?? homeForRole(me?.isAdmin ?? false), { replace: true });
      return;
    }
    if (result.kind === "continue") {
      setFlow(result.flow);
      return;
    }
    if (result.kind === "redirect") {
      // Kratos's "browser_location_change_required" — most commonly
      // aal2 escalation after a successful password submit when the
      // identity has TOTP enrolled. Native navigation is required so
      // Kratos's per-flow CSRF cookie hand-off works (XHR-following
      // the redirect leaves the browser holding a stale per-flow
      // cookie that fails the next POST's csrf check).
      window.location.assign(result.url);
      return;
    }
    // Error — surface into the flow messages via a local synthetic flow so
    // the renderer path handles it uniformly.
    showFlowError(result.message);
  };

  // Ends the current Kratos session. A browser-flow logout is a top-level
  // navigation to logout_url (see logoutBrowser); Kratos then returns the
  // browser to /login with no session, where the normal form shows.
  const onSignOut = async () => {
    setSigningOut(true);
    try {
      const url = await logoutBrowser();
      sessionStorage.removeItem("post_login_return_to");
      window.location.assign(url);
    } catch {
      setSigningOut(false);
      setInitError(
        t("login.signOutError", "Could not sign out. Clear this site's cookies, then reload the page."),
      );
    }
  };

  const signOutButton = (
    <Button size="small" loading={signingOut} onClick={() => void onSignOut()}>
      {t("login.signOut", "Sign out")}
    </Button>
  );

  // GH #917: passwordless passkey sign-in. Runs the WebAuthn discoverable-login
  // ceremony (no username typed — the authenticator supplies the user handle),
  // then reuses onFinish's "passkey" submit + result handling. A user cancel or
  // missing authenticator throws from navigator.credentials.get; we surface a
  // friendly message rather than the raw DOMException.
  const onPasskey = async () => {
    if (!flow) return;
    setPasskeyBusy(true);
    try {
      const fields = await passkeyLoginFields(flow);
      if (!fields) return;
      await onFinish("passkey", fields);
    } catch (err) {
      const message =
        err instanceof PasskeyWrongHostError
          ? t(
              "login.passkeyWrongHost",
              "Passkeys work only at {{host}}. Here, sign in with your password and authenticator code, or open the panel at {{host}}.",
              { host: err.rpId },
            )
          : t("login.passkeyError", "Passkey sign-in was cancelled or failed. Try again, or use your password.");
      showFlowError(message);
    } finally {
      setPasskeyBusy(false);
    }
  };

  // GH #917 follow-up: AAL2 security-key (webauthn 2FA) step. After the password
  // succeeds for an identity with a registered security key, Kratos returns an
  // aal2 flow carrying a webauthn group. Like passkey, it's a button-triggered
  // ceremony, not a field form — run get() and submit method=webauthn.
  const onWebauthn2fa = async () => {
    if (!flow) return;
    setPasskeyBusy(true);
    try {
      const fields = await webauthn2faLoginFields(flow);
      if (!fields) return;
      await onFinish("webauthn", fields);
    } catch (err) {
      const message =
        err instanceof PasskeyWrongHostError
          ? t(
              "login.passkeyWrongHost",
              "Passkeys work only at {{host}}. Here, sign in with your password and authenticator code, or open the panel at {{host}}.",
              { host: err.rpId },
            )
          : t("login.webauthnError", "Security-key sign-in was cancelled or failed. Try again.");
      showFlowError(message);
    } finally {
      setPasskeyBusy(false);
    }
  };

  const passkeyAvailable = !!flow && webauthnSupported() && flowHasPasskeyLogin(flow);
  const webauthn2faAvailable = !!flow && webauthnSupported() && flowHasWebauthn2faLogin(flow);

  return (
    <div
      style={{
        minHeight: "100vh",
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        padding: 16,
        background: token.colorBgLayout,
      }}
    >
      <Card style={{ width: "100%", maxWidth: 420 }}>
        <Space direction="vertical" size="large" style={{ width: "100%" }}>
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              gap: 12,
            }}
          >
            <img
              src={logoSrc}
              alt={brandName}
              // Prominent brand mark: scales with the viewport but is
              // capped so it never crowds the card or pushes fields below
              // the fold on small laptop/mobile screens. SVG keeps it crisp
              // on high-DPI displays at any size.
              style={{
                height: "clamp(96px, 16vw, 132px)",
                width: "auto",
                maxWidth: "100%",
              }}
            />
            <Typography.Title level={2} style={{ margin: 0 }}>
              {brandName}
            </Typography.Title>
          </div>

          {hostHint.show && (
            <Alert
              type="warning"
              showIcon
              message={t("login.hostnameWarningTitle")}
              description={
                hostHint.kind === "mismatch" ? (
                  <>
                    {t("login.hostnameWarningDescription")}{" "}
                    <Typography.Link href={hostHint.targetHref}>
                      {t("login.hostnameWarningOpenLink", {
                        hostname: hostHint.hostname,
                      })}
                    </Typography.Link>
                  </>
                ) : (
                  t("login.hostnameWarningDescription")
                )
              }
            />
          )}

          {initError && (
            <Alert message={initError} type="error" showIcon />
          )}

          {notLinked && (
            <Alert
              type="warning"
              showIcon
              message={t(
                "login.sessionNotLinked",
                "You are signed in with an identity that has no Jabali Panel account. Sign out, then sign in with your panel account.",
              )}
              action={signOutButton}
            />
          )}

          {loadingFlow && !initError && (
            <div style={{ textAlign: "center", padding: 24 }}>
              <Spin />
            </div>
          )}

          {DemoQuickEnter && flow ? (
            <Suspense fallback={null}>
              <DemoQuickEnter
                onEnter={(identifier, password) =>
                  void onFinish("password", { identifier, password })
                }
              />
            </Suspense>
          ) : null}
          {flow && (
            <FlowForm
              flow={flow}
              onFinish={onFinish}
              ceremonyAvailable={passkeyAvailable || webauthn2faAvailable}
              signOutButton={signOutButton}
            />
          )}

          {passkeyAvailable && (
            <>
              <Divider plain style={{ margin: "4px 0" }}>
                {t("login.orDivider", "or")}
              </Divider>
              <Button
                block
                icon={<span aria-hidden>🔑</span>}
                loading={passkeyBusy}
                onClick={() => void onPasskey()}
              >
                {t("login.passkeySignIn", "Sign in with a passkey")}
              </Button>
            </>
          )}

          {webauthn2faAvailable && (
            <>
              <Divider plain style={{ margin: "4px 0" }}>
                {t("login.orDivider", "or")}
              </Divider>
              <Button
                block
                icon={<span aria-hidden>🔐</span>}
                loading={passkeyBusy}
                onClick={() => void onWebauthn2fa()}
              >
                {t("login.webauthnSignIn", "Use your security key")}
              </Button>
            </>
          )}
        </Space>
      </Card>
    </div>
  );
};

type FlowFormProps = {
  flow: KratosFlow;
  onFinish: (group: string, values: Record<string, unknown>) => Promise<void>;
  // True when a passkey / security-key button is rendered outside this form.
  // Suppresses the "no credential method" warning for ceremony-only flows
  // (e.g. an AAL2 step whose only method is a security key).
  ceremonyAvailable?: boolean;
  // Shown with the "no credential method" warning, so a step with nothing
  // to fill in still has a way out.
  signOutButton?: ReactNode;
};

/**
 * Renders each credential group in the flow as its own AntD form section.
 * Kratos puts CSRF + method-selector nodes in "default"; the other groups
 * (usually just one at a time — "password" on AAL1, "totp" on AAL2) each
 * carry their own submit button. We pick the first non-default group to
 * render as the active section; the "default" nodes are included as
 * hidden inputs on submission.
 */
function FlowForm({ flow, onFinish, ceremonyAvailable, signOutButton }: FlowFormProps) {
  const { t } = useTranslation();
  const topErrors = flowMessages(flow);
  const activeGroup = pickActiveGroup(flow);

  if (!activeGroup) {
    // A ceremony-only step (e.g. AAL2 with just a security key) has no field
    // form — the passkey/security-key button outside this component drives it.
    // Still surface any top-level flow errors so a failed attempt is visible.
    if (ceremonyAvailable) {
      return (
        <>
          {topErrors.map((msg, i) => (
            <Alert key={i} message={msg} type="error" showIcon />
          ))}
        </>
      );
    }
    return (
      <Alert
        message={t("login.noCredentialMethod")}
        type="warning"
        showIcon
        action={signOutButton}
      />
    );
  }

  const fields = renderableFields(flow, activeGroup);
  return (
    <>
      {topErrors.map((msg, i) => (
        <Alert key={i} message={msg} type="error" showIcon />
      ))}
      <GroupForm
        groupName={activeGroup}
        fields={fields}
        onSubmit={(values) => onFinish(activeGroup, values)}
      />
    </>
  );
}

function pickActiveGroup(flow: KratosFlow): string | null {
  // Priority order: prefer the first non-default group that isn't one of
  // the "link existing session" helpers. In practice Kratos surfaces one
  // credential method per AAL step, so this loop returns either "password"
  // on AAL1 or the 2FA method on AAL2.
  const seen = new Set<string>();
  for (const node of flow.ui.nodes) {
    if (node.group === "default") continue;
    if (!seen.has(node.group)) seen.add(node.group);
  }
  // Preferred order if multiple groups show up at once. passkey + webauthn are
  // button-triggered ceremonies rendered outside the field form, so they are
  // deliberately excluded here (never rendered as an input group).
  const preferred = ["totp", "lookup_secret", "password"];
  for (const g of preferred) {
    if (seen.has(g)) return g;
  }
  const fieldGroups = [...seen].filter((g) => g !== "passkey" && g !== "webauthn");
  return fieldGroups[0] ?? null;
}

type GroupFormProps = {
  groupName: string;
  fields: RenderableField[];
  onSubmit: (values: Record<string, unknown>) => Promise<void>;
};

function GroupForm({ groupName, fields, onSubmit }: GroupFormProps) {
  const [submitting, setSubmitting] = useState(false);

  const submit = async (values: Record<string, unknown>) => {
    setSubmitting(true);
    try {
      await onSubmit(values);
    } finally {
      setSubmitting(false);
    }
  };

  const title = groupTitle(groupName);

  return (
    <Form
      layout="vertical"
      requiredMark={false}
      onFinish={submit}
      initialValues={Object.fromEntries(fields.map((f) => [f.name, f.value]))}
    >
      {title && (
        <Typography.Paragraph style={{ marginBottom: 8 }}>
          {title}
        </Typography.Paragraph>
      )}
      {fields.map((f) => renderField(f))}
      <Form.Item style={{ marginBottom: 0 }}>
        <Button type="primary" htmlType="submit" block loading={submitting}>
          {submitLabel(groupName)}
        </Button>
      </Form.Item>
    </Form>
  );
}

function renderField(f: RenderableField) {
  if (f.kind === "hidden") {
    // Hidden inputs (csrf_token, method) are tracked via the Form's
    // initialValues (set on GroupForm). We still declare the Form.Item so
    // the field is part of the form's value snapshot on submit; no inner
    // initialValue here (Form-level initialValues is the single owner).
    return (
      <Form.Item key={f.name} name={f.name} noStyle hidden>
        <Input type="hidden" />
      </Form.Item>
    );
  }
  if (f.kind === "submit") {
    // Kratos embeds submit buttons in the node tree; we render the primary
    // submit ourselves (see GroupForm), so skip to avoid duplicates.
    return null;
  }

  const Control =
    f.kind === "password" ? (
      <Input.Password autoComplete={f.autocomplete ?? "current-password"} />
    ) : (
      <Input
        type={f.kind}
        inputMode={f.kind === "number" || f.kind === "tel" ? "numeric" : undefined}
        autoComplete={f.autocomplete}
        autoFocus={f.kind === "email" || f.kind === "text"}
      />
    );

  return (
    <Form.Item
      key={f.name}
      name={f.name}
      label={f.label ?? humanizeName(f.name)}
      rules={[{ required: f.required, message: i18n.t("login.fieldRequired") }]}
      help={f.errors.length ? f.errors.join("; ") : undefined}
      validateStatus={f.errors.length ? "error" : undefined}
      // GH #545: operators keep entering their email here and get "invalid
      // credentials" — login is by username (the email is contact-only in the
      // identity schema). Nudge them on the identifier field.
      extra={f.name === "identifier" ? i18n.t("login.identifierHint") : undefined}
    >
      {Control}
    </Form.Item>
  );
}

function humanizeName(name: string): string {
  // "identifier" → "Identifier", "totp_code" → "Totp code", etc. Kratos
  // usually supplies a label in node.meta.label.text so this is a fallback
  // for nodes that don't.
  const spaced = name.replace(/_/g, " ");
  return spaced.charAt(0).toUpperCase() + spaced.slice(1);
}

function groupTitle(group: string): string | null {
  switch (group) {
    case "totp":
      return i18n.t("login.totpHint");
    case "lookup_secret":
      return i18n.t("login.backupCodeHint");
    case "password":
      return null; // Email + Password labels are self-explanatory.
    case "webauthn":
      return i18n.t("login.webauthnHint");
    default:
      return null;
  }
}

function submitLabel(group: string): string {
  switch (group) {
    case "totp":
    case "lookup_secret":
      return i18n.t("login.submitVerify");
    default:
      return i18n.t("login.submitSignIn");
  }
}
