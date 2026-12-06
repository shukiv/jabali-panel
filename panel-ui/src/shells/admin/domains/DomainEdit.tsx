// DomainEdit — admin domain editor. Tabs split General / SSL / Caching /
// Network / Security / Email so the page stops being a 1500px scroll. Each
// tab owns one section component; General hosts the basic Form
// (name/doc_root/enabled/custom directives + Save).
import { useTranslation } from "react-i18next";
import { useEffect } from "react";
import { Alert, Button, Card, Form, Input, Space, Spin, Switch, Tabs, Typography } from "antd";
import { feedback } from "../../../lib/feedback"; // GH #970: themed toasts
import { CheckOutlined, CloseOutlined } from "@icons";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "react-router";

import { useOneQuery, useUpdateMutation } from "../../../hooks/useQueries";
import { useSetBreadcrumbs } from "../../../components/admin/BreadcrumbContext";
import { ownerResourceCrumbs, adminLinks, ownerLabel } from "../../../components/admin/entityLinks";
import type { Domain } from "../../../components/domains/types";
import { DomainEmailSection } from "./DomainEmailSection";
import { DomainMailProviderSection } from "./DomainMailProviderSection";
import { DomainIPACLSection } from "./DomainIPACLSection";
import { DomainBotExclusionSection } from "./DomainBotExclusionSection";
import { DomainDirectoryPrivacySection } from "./DomainDirectoryPrivacySection";
import { DomainListenIPSection } from "./DomainListenIPSection";
import { DomainMailboxesSection } from "./DomainMailboxesSection";
import { DomainNginxSection } from "../../DomainSettingsButton";
import { DomainSSLSection } from "./DomainSSLSection";
import { PANEL_SSL_TAB } from "../../../components/ssl/panelCertStatus";
import { DomainOwnershipPanel } from "../../../components/domains/DomainOwnershipPanel";
import { DomainAliasesPanel } from "../../../components/domains/DomainAliasesPanel";
import { DomainSkipAutoSANToggle } from "./DomainSkipAutoSANToggle";
import { DomainXmlrpcSection } from "./DomainXmlrpcSection";
import { DomainWafModeSection } from "./DomainWafModeSection";
import { DomainCacheSection } from "../../../components/DomainCacheSection";
import { DomainMTASTSSection } from "./DomainMTASTSSection";
import { DomainMailTLSSection } from "./DomainMailTLSSection";
import { DomainDeliverabilitySection } from "./DomainDeliverabilitySection";
import { DomainStatsPanel } from "../../../components/domains/DomainStatsPanel";
import { DomainRateLimitSection } from "./DomainRateLimitSection";
import { DomainPHPMaxChildrenSection } from "./DomainPHPMaxChildrenSection";
import { DomainPHPDedicatedSection } from "./DomainPHPDedicatedSection";
import { ReverseProxyPortControl } from "../../../components/domains/ReverseProxyPortControl";
import { isOwnershipPending } from "../../../components/domains/ownership";

export type DomainEditInput = {
  is_enabled?: boolean;
  doc_root?: string;
  temp_url_enabled?: boolean;
  create_www?: boolean;
  bot_challenge_exempt?: boolean;
  bot_challenge_include?: boolean;
  block_ai_crawlers?: boolean;
  redirect_www?: boolean;
};

export const DomainEdit = () => {
  const { t } = useTranslation();
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [form] = Form.useForm<DomainEditInput>();

  const { data: domain, isLoading } = useOneQuery<Domain>({
    resource: "domains",
    id,
  });
  const updateMutation = useUpdateMutation<Domain, DomainEditInput>({
    resource: "domains",
  });
  // The single-domain GET doesn't carry the owner's username (only the list
  // enriches it), so fetch the owner for the breadcrumb + Owner link (#483).
  const ownerQ = useOneQuery<{ id: string; username?: string | null }>({
    resource: "users",
    id: domain?.user_id,
    enabled: !!domain?.user_id,
  });

  useEffect(() => {
    if (domain) {
      form.setFieldsValue({
        is_enabled: domain.is_enabled,
        doc_root: domain.doc_root,
        temp_url_enabled: domain.temp_url_enabled,
        create_www: domain.create_www,
        bot_challenge_exempt: domain.bot_challenge_exempt,
        bot_challenge_include: domain.bot_challenge_include,
        block_ai_crawlers: domain.block_ai_crawlers,
        redirect_www: domain.redirect_www,
      });
    }
  }, [domain, form]);

  useSetBreadcrumbs(
    domain
      ? [
          ...ownerResourceCrumbs(
            { id: domain.user_id, username: ownerQ.data?.username ?? domain.username },
            { key: "domains", label: "Domains" },
          ),
          { title: domain.name },
        ]
      : null,
  );

  const handleFinish = async (values: DomainEditInput) => {
    if (!id) return;
    try {
      await updateMutation.mutateAsync({ id, input: values });
      feedback.message.success("Domain updated");
      navigate("/jabali-admin/domains");
    } catch (err: unknown) {
      const msg =
        err instanceof Error ? err.message : "Failed to update domain";
      feedback.message.error(msg);
    }
  };

  if (isLoading && !domain) {
    return (
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          minHeight: 240,
        }}
      >
        <Spin />
      </div>
    );
  }

  if (!domain) {
    return null;
  }

  const generalTab = (
    <Form<DomainEditInput> form={form} layout="vertical" onFinish={handleFinish}>
      <Form.Item label={t("domainedit.name")}>
        <Typography.Text>{domain.name}</Typography.Text>
      </Form.Item>

      <Form.Item
        label={t("domainedit.doc_root")}
        name="doc_root"
        extra="Must be under the owner's home directory. Changing it re-points the vhost on the next sync and creates the new directory — existing files are NOT moved. Leave blank to reset to the default public_html."
      >
        <Input placeholder="auto-generated (default public_html)" allowClear />
      </Form.Item>

      {domain.reverse_proxy_port ? (
        <Form.Item label="Reverse proxy">
          <ReverseProxyPortControl
            domainId={domain.id}
            domainName={domain.name}
            port={domain.reverse_proxy_port}
          />
        </Form.Item>
      ) : null}

      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 24 }}>
        <Form.Item name="is_enabled" valuePropName="checked" noStyle>
          <Switch
            checkedChildren={<CheckOutlined />}
            unCheckedChildren={<CloseOutlined />}
          />
        </Form.Item>
        <Typography.Text>Enabled</Typography.Text>
      </div>

      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 24 }}>
        <Form.Item name="temp_url_enabled" valuePropName="checked" noStyle>
          <Switch
            checkedChildren={<CheckOutlined />}
            unCheckedChildren={<CloseOutlined />}
          />
        </Form.Item>
        <Typography.Text>
          Preview URL (&lt;slug&gt;.preview.&lt;panel-hostname&gt; serves this docroot)
        </Typography.Text>
      </div>

      {!domain.web_disabled && !domain.name.startsWith("www.") ? (
        <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 24 }}>
          <Form.Item name="create_www" valuePropName="checked" noStyle>
            <Switch
              checkedChildren={<CheckOutlined />}
              unCheckedChildren={<CloseOutlined />}
            />
          </Form.Item>
          <Typography.Text>
            www.{domain.name} in the certificate (on also adds a www record when this server hosts the DNS)
          </Typography.Text>
        </div>
      ) : null}

      {!domain.web_disabled && !domain.name.startsWith("www.") ? (
        <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 24 }}>
          <Form.Item name="redirect_www" valuePropName="checked" noStyle>
            <Switch
              aria-label={`Redirect www.${domain.name} to ${domain.name}`}
              checkedChildren={<CheckOutlined />}
              unCheckedChildren={<CloseOutlined />}
            />
          </Form.Item>
          <Typography.Text>
            Redirect www.{domain.name} to {domain.name}
            <Typography.Text type="secondary" style={{ display: "block", fontSize: 12 }}>
              Permanent 301, keeping the path and query string, so search engines index one name.
            </Typography.Text>
          </Typography.Text>
        </div>
      ) : null}

      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 24 }}>
        <Form.Item name="bot_challenge_exempt" valuePropName="checked" noStyle>
          <Switch
            checkedChildren={<CheckOutlined />}
            unCheckedChildren={<CloseOutlined />}
          />
        </Form.Item>
        <Typography.Text>
          Exempt from bot-detection challenge
          <Typography.Text type="secondary" style={{ display: "block", fontSize: 12 }}>
            Skip the server-wide AppSec bot challenge on this site — for
            API/webhook-heavy domains whose non-browser clients can&apos;t solve
            it. Also covers www.&lt;domain&gt;. Effective when bot detection is on
            server-wide in <b>All sites</b> mode (Security → CrowdSec → Bot
            Detection).
          </Typography.Text>
        </Typography.Text>
      </div>

      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 24 }}>
        <Form.Item name="bot_challenge_include" valuePropName="checked" noStyle>
          <Switch
            checkedChildren={<CheckOutlined />}
            unCheckedChildren={<CloseOutlined />}
          />
        </Form.Item>
        <Typography.Text>
          Include in bot-detection challenge
          <Typography.Text type="secondary" style={{ display: "block", fontSize: 12 }}>
            Challenge suspected bots on this site (and www.&lt;domain&gt;).
            Effective only when bot detection is on server-wide in{" "}
            <b>Selected domains</b> mode; in that mode, sites not marked here are
            left alone.
          </Typography.Text>
        </Typography.Text>
      </div>

      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 24 }}>
        <Form.Item name="block_ai_crawlers" valuePropName="checked" noStyle>
          <Switch
            aria-label="Block AI crawlers"
            checkedChildren={<CheckOutlined />}
            unCheckedChildren={<CloseOutlined />}
          />
        </Form.Item>
        <Typography.Text>
          Block AI crawlers
          <Typography.Text type="secondary" style={{ display: "block", fontSize: 12 }}>
            Refuse (403) the crawlers and assistants of AI companies (GPTBot,
            ClaudeBot, CCBot, PerplexityBot and others). Search engines such as
            Googlebot and Bingbot still crawl the site. Only bots that name
            themselves are stopped. The owner can change this too.
          </Typography.Text>
        </Typography.Text>
      </div>

      <Form.Item>
        <Button type="primary" htmlType="submit" loading={updateMutation.isPending}>
          Save
        </Button>
      </Form.Item>
    </Form>
  );

  // Panel-hostname row (ADR-0048) is mail-only: no HTTP vhost, no
  // per-tenant SSL cert (the singleton panel cert covers it via SAN),
  // no docroot. Hide tabs that don't apply; render the rest with an
  // explanatory banner so the operator knows where to manage SSL.
  const isPanelPrimary = !!domain.is_panel_primary;

  const sslTab = {
    key: "ssl",
    label: "SSL / HTTPS",
    children: (
      <Space direction="vertical" style={{ width: "100%" }} size="large">
        <DomainSSLSection
          domainId={domain.id}
          domainName={domain.name}
          sslEnabled={!!domain.ssl_enabled}
          ownershipPending={isOwnershipPending(domain)}
          onToggled={() =>
            qc.invalidateQueries({ queryKey: ["one", "domains", id] })
          }
        />
        <DomainSkipAutoSANToggle domainId={domain.id} />
      </Space>
    ),
  };

  const cacheTab = {
    key: "cache",
    label: "Caching",
    children: <DomainCacheSection domainId={domain.id} />,
  };

  const networkTab = {
    key: "network",
    label: "Network",
    children: (
      <DomainListenIPSection
        domainId={domain.id}
        listenIPv4ID={domain.listen_ipv4_id ?? null}
        listenIPv6ID={domain.listen_ipv6_id ?? null}
        listenIPv4={domain.listen_ipv4 ?? null}
        listenIPv6={domain.listen_ipv6 ?? null}
      />
    ),
  };

  const nginxTab = {
    key: "nginx",
    label: "Nginx",
    children: <DomainNginxSection domain={domain} />,
  };

  const securityTab = {
    key: "security",
    label: "Security",
    // Each setting is its own titled small card, so a section's Add button
    // and list read as one unit, apart from the next setting (GH #2328).
    children: (
      <Space direction="vertical" style={{ width: "100%" }} size="large">
        <Card size="small" title="IP Allow / Deny">
          <DomainIPACLSection domainId={domain.id} />
        </Card>
        <Card size="small" title="Rate limits">
          <DomainRateLimitSection
            domainId={domain.id}
            rateLimitRPS={domain.rate_limit_rps ?? 0}
            connectionLimit={domain.connection_limit ?? 0}
          />
        </Card>
        <Card size="small" title="PHP workers for this site">
          <DomainPHPMaxChildrenSection domainId={domain.id} phpMaxChildren={domain.php_max_children} />
        </Card>
        <Card size="small" title="Dedicated PHP master">
          <DomainPHPDedicatedSection domainId={domain.id} />
        </Card>
        <Card size="small" title="Bot detection: paths that skip the challenge">
          <DomainBotExclusionSection
            domainId={domain.id}
            domainName={domain.name}
          />
        </Card>
        <Card size="small" title="Block xmlrpc.php">
          <DomainXmlrpcSection domainId={domain.id} />
        </Card>
        <Card size="small" title="WAF">
          <DomainWafModeSection domainId={domain.id} />
        </Card>
        <Card size="small" title="Directory Privacy">
          <DomainDirectoryPrivacySection
            domainId={domain.id}
            domainName={domain.name}
          />
        </Card>
      </Space>
    ),
  };

  const emailTab = {
    key: "email",
    label: "Email",
    children: (
      <Space direction="vertical" style={{ width: "100%" }} size="large">
        <div>
          <Typography.Title level={5} style={{ marginTop: 0 }}>
            Mail provider
          </Typography.Title>
          <DomainMailProviderSection
            domainId={domain.id}
            mailProvider={domain.mail_provider}
            m365Onmicrosoft={domain.m365_onmicrosoft}
            googleDkim={domain.google_dkim}
          />
        </div>
        <div>
          <Typography.Title level={5}>
            Incoming + Outgoing
          </Typography.Title>
          <DomainEmailSection domainId={domain.id} />
        </div>
        <div>
          <Typography.Title level={5}>Mailboxes</Typography.Title>
          <DomainMailboxesSection domainId={domain.id} />
        </div>
        <div>
          <Typography.Title level={5}>Mail TLS</Typography.Title>
          <DomainMailTLSSection domainId={domain.id} />
        </div>
        <div>
          <Typography.Title level={5}>MTA-STS</Typography.Title>
          <DomainMTASTSSection domainId={domain.id} />
        </div>
        <div>
          <Typography.Title level={5}>Deliverability</Typography.Title>
          <DomainDeliverabilitySection domainName={domain.name} />
        </div>
      </Space>
    ),
  };

  const tabs = isPanelPrimary
    ? [{ key: "general", label: "General", children: generalTab }, emailTab]
    : [
        { key: "general", label: "General", children: generalTab },
        // Requests and bandwidth per day and visitors by country.
        { key: "statistics", label: "Statistics", children: <DomainStatsPanel domainId={domain.id} /> },
        sslTab,
        // GH #1625: web aliases, with Approve / Revoke. None without web hosting.
        ...(domain.web_disabled
          ? []
          : [{ key: "aliases", label: "Aliases", children: <DomainAliasesPanel domain={domain} admin /> }]),
        cacheTab,
        networkTab,
        nginxTab,
        securityTab,
        emailTab,
      ];

  const ownerRef = { id: domain.user_id, username: ownerQ.data?.username ?? domain.username };

  return (
    <Space direction="vertical" size="middle" style={{ width: "100%" }}>
      <Card>
        <Typography.Title level={3} style={{ marginTop: 0, marginBottom: 4 }}>
          Edit domain — {domain.name}
        </Typography.Title>
        <Typography.Paragraph type="secondary" style={{ marginBottom: 16 }}>
          Owner: <Link to={adminLinks.user(domain.user_id)}>{ownerLabel(ownerRef)}</Link>
        </Typography.Paragraph>
        {/* GH #1816: ownership proof, with Approve / Revoke. */}
        <DomainOwnershipPanel domain={domain} admin />
        {isPanelPrimary && (
          <Alert
            type="info"
            showIcon
            style={{ marginBottom: 16 }}
            message={t("domainedit.panel_hostname_domain_mail_only")}
            description={
              <>
                This row backs the panel hostname's mail service (DKIM,
                Stalwart, MTA-STS). It has no HTTP vhost, docroot, or
                per-domain SSL cert. Manage the panel's TLS cert at{" "}
                <Link to={PANEL_SSL_TAB}>
                  SSL Manager &rarr; Panel SSL
                </Link>
                . Caching, listen IPs, IP ACLs, and Directory Privacy
                don't apply here and are hidden.
              </>
            }
          />
        )}
        <Tabs items={tabs} defaultActiveKey="general" destroyInactiveTabPane />
      </Card>
    </Space>
  );
};
