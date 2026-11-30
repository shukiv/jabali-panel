import { useCallback, useEffect, useState } from "react";
import { Alert, Button, Card, Form, Input, Popconfirm, Space, Tag, Typography } from "antd";
import { feedback } from "../../../lib/feedback"; // GH #970: themed toasts

import { apiClient } from "../../../apiClient";

// FreeHostnameCard — Server Settings → General. Activate a free
// <ip>.jabalihosted.com hostname on an already-installed box (JAB-213): the
// panel emails a 6-digit code to verify the address, then claims a hostname
// derived from this box's public IP + switches the panel to it. cPanel-cprapid
// equivalent. The manual-hostname path is unaffected; this is purely additive.
//
// The card reads what the server actually holds (GET free-hostname), so it can
// also say when the server's IP moved, release a name nothing uses any more,
// and release a name a claim replaced (kept until it is released).

type Step = "idle" | "code_sent";

interface FreeHostnameStatus {
  registered: boolean;
  fqdn?: string;
  hostname: string;
  public_ipv4?: string;
  label_ipv4?: string;
  in_use: boolean;
  used_by?: string[];
  ip_moved: boolean;
  previous?: { fqdn: string; used_by?: string[] };
}

interface ClaimResponse {
  fqdn: string;
  released?: string;
  previous_in_use?: string;
  release_failed?: string;
}

export const FreeHostnameCard = () => {
  const [status, setStatus] = useState<FreeHostnameStatus | null>(null);
  const [step, setStep] = useState<Step>("idle");
  const [email, setEmail] = useState<string>("");
  const [code, setCode] = useState<string>("");
  const [sending, setSending] = useState(false);
  const [claiming, setClaiming] = useState(false);
  const [releasing, setReleasing] = useState<"" | "current" | "previous">("");

  const load = useCallback(async () => {
    try {
      const resp = await apiClient.get<FreeHostnameStatus>("/admin/settings/free-hostname");
      setStatus(resp.data);
    } catch {
      // Without the status, fall back to the panel hostname: a free name in
      // use shows as active (no claim form, no release).
      try {
        const resp = await apiClient.get<{ hostname?: string }>("/admin/settings");
        const hostname = resp.data.hostname ?? "";
        const active = hostname.endsWith(".jabalihosted.com");
        setStatus({
          registered: active,
          fqdn: active ? hostname : undefined,
          hostname,
          in_use: active,
          used_by: active ? ["panel hostname"] : undefined,
          ip_moved: false,
        });
      } catch {
        /* non-fatal for this card: it then offers the claim form */
      }
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const registered = status?.registered ?? false;
  const fqdn = status?.fqdn ?? "";
  const inUse = status?.in_use ?? false;
  const usedBy = status?.used_by ?? [];
  const moved = status?.ip_moved ?? false;
  const previous = status?.previous;
  // The claim form shows when there is no name, or when the name no longer
  // matches the server's address.
  const showClaim = !registered || moved;

  const sendCode = async () => {
    setSending(true);
    try {
      await apiClient.post("/admin/settings/free-hostname/register", { email: email.trim() });
      setStep("code_sent");
      feedback.message.success(`Verification code sent to ${email.trim()}`);
    } catch (e: unknown) {
      feedback.message.error(errText(e, "Could not send the code"));
    } finally {
      setSending(false);
    }
  };

  const claim = async () => {
    setClaiming(true);
    try {
      const resp = await apiClient.post<ClaimResponse>("/admin/settings/free-hostname/claim", {
        email: email.trim(),
        code: code.trim(),
      });
      setStep("idle");
      setCode("");
      feedback.message.success(
        `Hostname activated: ${resp.data.fqdn}. DNS and TLS are provisioning; the panel URL changes to the new hostname shortly.` +
          (resp.data.released ? ` ${resp.data.released} was released.` : ""),
      );
      if (resp.data.previous_in_use) {
        feedback.message.warning(
          `${resp.data.previous_in_use} is still in use, so it was kept. Release it on this card once nothing uses it.`,
        );
      }
      if (resp.data.release_failed) {
        feedback.message.warning(
          `${resp.data.release_failed} could not be released now. Release it on this card later.`,
        );
      }
      await load();
    } catch (e: unknown) {
      feedback.message.error(errText(e, "Could not claim the hostname"));
      const code = (e as { response?: { data?: { error?: string } } })?.response?.data?.error;
      if (code === "same_address" || code === "previous_pending") {
        // The code is spent (or no use now): start again from the email.
        setStep("idle");
        setCode("");
        await load();
      }
    } finally {
      setClaiming(false);
    }
  };

  const release = async (which: "current" | "previous") => {
    setReleasing(which);
    try {
      const resp = await apiClient.post<{ released: string }>("/admin/settings/free-hostname/release", {
        previous: which === "previous",
      });
      feedback.message.success(`${resp.data.released} was released`);
      await load();
    } catch (e: unknown) {
      feedback.message.error(errText(e, "Could not release the hostname"));
    } finally {
      setReleasing("");
    }
  };

  const releaseButton = (which: "current" | "previous", name: string) => (
    <Popconfirm
      title={`Release ${name}?`}
      description={
        which === "current"
          ? "The hostname service deletes its DNS records right away, and this server stops checking in for it."
          : "The hostname service deletes its DNS records right away."
      }
      onConfirm={() => void release(which)}
    >
      <Button danger loading={releasing === which}>
        Release {name}
      </Button>
    </Popconfirm>
  );

  const stillUsed = (names: string[]) => `Still used by: ${names.join(", ")}. Move them to another name first.`;

  return (
    <Card
      title={
        <>
          Free Jabali hostname {registered && inUse && !moved && <Tag color="green">active</Tag>}
          {registered && moved && <Tag color="orange">address changed</Tag>}
        </>
      }
      style={{ marginBottom: 16 }}
    >
      <Typography.Paragraph type="secondary" style={{ marginTop: 0 }}>
        Get a public hostname like <code>203-0-113-7.jabalihosted.com</code> with automatic
        DNS + TLS, derived from this server's public IP. We email a one-time code to verify
        the address (stored only for contact about the hostname).
      </Typography.Paragraph>

      {previous && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 16 }}
          message={`${previous.fqdn} was replaced and is not released yet`}
          description={
            previous.used_by?.length
              ? stillUsed(previous.used_by)
              : "Nothing uses it any more. Release it so it stops resolving to an address this server may no longer have."
          }
          action={previous.used_by?.length ? undefined : releaseButton("previous", previous.fqdn)}
        />
      )}

      {registered && moved && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 16 }}
          message={`${fqdn} points at ${status?.label_ipv4}, but this server's public IPv4 is now ${status?.public_ipv4}`}
          description={
            <>
              The hostname service removes {fqdn} 7 days after this server first checks in from the new
              address. Claim a hostname for the new address below: the panel switches to it and releases {fqdn}.
              {usedBy.length === 0 && <> Nothing uses {fqdn}, so you can also release it now.</>}
            </>
          }
        />
      )}
      {registered && !moved && inUse && (
        <Alert
          type="success"
          showIcon
          message={`This panel uses ${fqdn}`}
          description={`DNS and certificates are managed automatically. To switch to your own domain, set the hostname on the General tab, then release ${fqdn} here.`}
        />
      )}
      {registered && !moved && !inUse && (
        <Alert
          type="info"
          showIcon
          message={`${fqdn} is still registered to this server`}
          description={
            usedBy.length
              ? `The panel uses ${status?.hostname}. ${stillUsed(usedBy)}`
              : `The panel uses ${status?.hostname}. Release ${fqdn} if you no longer need it.`
          }
          action={usedBy.length ? undefined : releaseButton("current", fqdn)}
        />
      )}
      {registered && moved && usedBy.length === 0 && (
        <div style={{ marginBottom: 16 }}>{releaseButton("current", fqdn)}</div>
      )}

      {showClaim && (
        <Form layout="vertical" style={{ maxWidth: 420 }}>
          <Form.Item label="Email">
            <Input
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder="you@example.com"
              disabled={step === "code_sent"}
            />
          </Form.Item>
          {step === "idle" ? (
            <Button type="primary" loading={sending} disabled={!email.includes("@")} onClick={sendCode}>
              Send verification code
            </Button>
          ) : (
            <Space direction="vertical" style={{ width: "100%" }}>
              <Form.Item label="6-digit code" style={{ marginBottom: 8 }}>
                <Input
                  value={code}
                  onChange={(e) => setCode(e.target.value.replace(/[^0-9]/g, ""))}
                  maxLength={6}
                  placeholder="123456"
                />
              </Form.Item>
              <Space>
                <Button type="primary" loading={claiming} disabled={code.length !== 6} onClick={claim}>
                  {moved ? "Claim for the new address" : "Activate hostname"}
                </Button>
                <Button type="link" onClick={() => setStep("idle")}>
                  Use a different email
                </Button>
              </Space>
            </Space>
          )}
        </Form>
      )}
    </Card>
  );
};

function errText(e: unknown, fallback: string): string {
  const anyErr = e as { response?: { data?: { message?: string; error?: string } } };
  return anyErr?.response?.data?.message || anyErr?.response?.data?.error || fallback;
}
