// MyProfileBackupCard — user-shell self-backup card. Generate full
// backup of the caller's account; list recent self-backups; download
// when a row is succeeded. Mirrors AdminBackupsPage data shape but
// scoped via /me/backups (auth-gated to caller's user_id).
import { useTranslation } from "react-i18next";
import { useBackupDownloadPrepare } from "../../utils/backupDownload";
import { Button, Card, Grid, Input, Select, Space, Table, Tag, Tooltip, Typography } from "antd";
import { feedback } from "../../lib/feedback"; // GH #970: themed toasts
import { backupTypeColor, backupTypeLabel } from "../../utils/backupType";
import { RowActions, type RowAction } from "../../components/RowActions";
import { BackupStatusTag } from "../../components/backups/BackupStatusTag";
import { BackupDeletingTag } from "../../components/backups/BackupDeletingTag";
import { BackupBulkDeleteButton } from "../../components/backups/BackupBulkDeleteButton";
import { useBackupBulkDelete } from "../../components/backups/useBackupBulkDelete";
import { backupArtifactEligibility, isRestoreKind } from "../../components/backups/backupArtifact";
import { backupArtifactActions } from "../../components/backups/backupArtifactActions";
import { cancelBackup } from "../../components/backups/cancelBackup";
import { RestoreFromUploadDrawer } from "../admin/backups/RestoreFromUploadDrawer";
import { CloseOutlined, DeleteOutlined, ReloadOutlined, SaveOutlined, WarningOutlined } from "@icons";
import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";

import { apiClient } from "../../apiClient";
import { useListQuery } from "../../hooks/useQueries";
import { extractApiError } from "../../apiErrors";
import { humanBytes as formatBytes } from "../../utils/bytes";
import { RestoreDrawer } from "./RestoreDrawer";
import { Timestamp } from "../../components/Timestamp";

type MyBackup = {
  id: string;
  kind?: string;
  status: string;
  content?: string;
  bytes_total: number;
  bytes_added: number;
  created_at: string;
  error_text?: string;
  /** GH #2998: marked for deletion; the background worker forgets its snapshots. */
  delete_pending?: boolean;
};

// GH #1044: restore jobs share this list (kind=account_restore). A restore is
// not a downloadable/deletable backup artifact and has no size — its row drops
// the backup-only bits. Eligibility + the restore-kind check live in the shared
// backupArtifact module (JAB-332).
const isRestoreRow = (row: MyBackup): boolean => isRestoreKind(row.kind);

export const MyProfileBackupCard = () => {
  const { t } = useTranslation();
  const dl = useBackupDownloadPrepare("me"); // GH #1408: prepare-then-download
  const [restoreUploadOpen, setRestoreUploadOpen] = useState(false); // GH #1408
  const screens = Grid.useBreakpoint();
  const [submitting, setSubmitting] = useState(false);
  const [restoreId, setRestoreId] = useState<string | null>(null);
  const [content, setContent] = useState<string>("full");
  const [compression, setCompression] = useState<string>("");
  const [destinationId, setDestinationId] = useState<string>("");
  // GH #2505: page on the server — the list holds every backup of the
  // account, not just the first page the browser happened to load.
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(10);
  const query = useListQuery<MyBackup>({ resource: "me/backups", params: { page, pageSize } });

  // A delete or refetch can empty the current page while earlier pages still
  // hold rows — step back one page rather than show an empty table.
  useEffect(() => {
    if (page > 1 && query.isSuccess && query.total > 0 && query.items.length === 0) {
      setPage(page - 1);
    }
  }, [page, query.isSuccess, query.total, query.items]);

  // Destinations this tenant may target (GH #454). The backend returns only
  // the kinds allowed by the hosting package (id/name/kind — no secrets), plus
  // allow_local for the plain local default.
  const destQuery = useQuery({
    queryKey: ["me-backup-destinations"],
    queryFn: async () =>
      (
        await apiClient.get<{ data: { id: string; name: string; kind: string }[]; allow_local: boolean }>(
          "/me/backups/destinations",
        )
      ).data,
  });
  const dests = destQuery.data?.data ?? [];
  const allowLocal = destQuery.data?.allow_local ?? false;
  const destOptions = [
    ...(allowLocal ? [{ value: "", label: "Local (default)" }] : []),
    ...dests.map((d) => ({ value: d.id, label: `${d.name} (${d.kind})` })),
  ];

  // GH #454: tenant-editable backup exclusions (~/.backupignore). Loaded from
  // and saved to the caller's own home file; layered onto the global exclude
  // list at backup time. `exclDirty` stops a background refetch from clobbering
  // in-progress edits.
  const [exclusions, setExclusions] = useState<string>("");
  const [exclDirty, setExclDirty] = useState(false);
  const [savingExcl, setSavingExcl] = useState(false);
  const exclQuery = useQuery({
    queryKey: ["me-backup-exclusions"],
    queryFn: async () =>
      (await apiClient.get<{ patterns: string }>("/me/backups/exclusions")).data,
  });
  useEffect(() => {
    if (exclQuery.data && !exclDirty) setExclusions(exclQuery.data.patterns ?? "");
  }, [exclQuery.data, exclDirty]);

  const handleSaveExclusions = async () => {
    setSavingExcl(true);
    try {
      await apiClient.put("/me/backups/exclusions", { patterns: exclusions });
      feedback.message.success("Backup exclusions saved");
      setExclDirty(false);
      exclQuery.refetch();
    } catch (err) {
      feedback.message.error(extractApiError(err, "Save failed"));
    } finally {
      setSavingExcl(false);
    }
  };

  const handleCreate = async () => {
    setSubmitting(true);
    try {
      await apiClient.post("/me/backups", { content, compression, destination_id: destinationId });
      feedback.message.success("Backup queued");
      query.refetch();
    } catch (err) {
      feedback.message.error(err instanceof Error ? err.message : "Create failed");
    } finally {
      setSubmitting(false);
    }
  };

  // GH #2245: the owner can cancel a queued or running backup of their
  // account, including one from an admin schedule.
  const handleCancel = async (id: string) => {
    await cancelBackup(`/me/backups/${id}/cancel`);
    query.refetch();
  };

  // Delete marks the backup; a background worker removes its snapshots shortly
  // after (GH #2998), so the row stays with a "Deleting…" tag until then.
  const handleDelete = async (id: string) => {
    try {
      await apiClient.delete(`/me/backups/${id}`);
      feedback.message.success(t("backupdelete.queued_single"));
      query.refetch();
    } catch (err) {
      feedback.message.error(extractApiError(err, t("backupdelete.single_failed")));
    }
  };

  const deletable = (row: MyBackup) =>
    backupArtifactEligibility({
      status: row.status,
      kind: row.kind ?? "account_backup",
      deletePending: row.delete_pending,
    }).canDelete;
  const bulk = useBackupBulkDelete(
    "/me/backups/bulk-delete",
    () => void query.refetch(),
    (query.items ?? []).filter(deletable).map((r) => r.id),
  );

  const backupActions = (
        <Space wrap>
          <Select
            value={content}
            onChange={setContent}
            style={{ minWidth: 150 }}
            options={[
              { value: "full", label: "Full account" },
              { value: "files", label: "Files only" },
              { value: "database", label: "Databases only" },
            ]}
          />
          <Select
            value={compression}
            onChange={setCompression}
            style={{ minWidth: 140 }}
            options={[
              { value: "", label: "Auto compression" },
              { value: "max", label: "Max compression" },
              { value: "off", label: "No compression" },
            ]}
          />
          {destOptions.length > 0 && (
            <Select
              value={destinationId}
              onChange={setDestinationId}
              style={{ minWidth: 180 }}
              placeholder={t("myprofilebackupcard.destination")}
              options={destOptions}
            />
          )}
          <Button onClick={() => setRestoreUploadOpen(true)}>
            Restore from upload
          </Button>
          <Button
            type="primary"
            loading={submitting}
            disabled={destOptions.length === 0}
            onClick={handleCreate}
          >
            Generate backup
          </Button>
        </Space>
  );

  return (
    <Card
      title={
        <span>
          <SaveOutlined style={{ marginRight: 8 }} />
          My backups
        </span>
      }
      extra={screens.md ? backupActions : undefined}
    >
      {!screens.md ? (
        <div style={{ width: "100%", marginBottom: 12 }}>{backupActions}</div>
      ) : null}
      <Typography.Paragraph type="secondary" style={{ marginTop: 0 }}>
        A full backup bundles your home directory, databases, and mailboxes
        into a portable tar.zst you can download. Backups are deduplicated
        on the server, so repeat runs only store what actually changed.
      </Typography.Paragraph>
      {bulk.selected.length > 0 && (
        <Space style={{ marginBottom: 8 }}>
          <BackupBulkDeleteButton count={bulk.selected.length} busy={bulk.busy} onConfirm={() => void bulk.run()} />
          <Button type="link" onClick={bulk.clear}>
            {t("backupdelete.clear_selection")}
          </Button>
        </Space>
      )}
      <Table<MyBackup>
        rowKey="id"
        rowSelection={{
          selectedRowKeys: bulk.selected,
          getCheckboxProps: (row) => ({ disabled: !deletable(row) }),
          onSelect: (row, on) => bulk.toggle([row.id], on),
          onSelectAll: (on, _rows, changed) => bulk.toggle(changed.filter(deletable).map((r) => r.id), on),
        }}
        loading={query.isLoading}
        dataSource={query.items ?? []}
        pagination={{
          current: page,
          pageSize,
          total: query.total,
          showSizeChanger: true,
          pageSizeOptions: [10, 25, 50, 100],
          onChange: (p, s) => {
            setPage(s !== pageSize ? 1 : p);
            setPageSize(s);
          },
        }}
        scroll={{ x: "max-content" }}
        columns={[
          {
            title: "Created",
            dataIndex: "created_at",
            render: (t: string) => <Timestamp value={t} />,
          },
          {
            // GH #454: show what each backup captured (full / database /
            // files). GH #1044: the kind is REAL, not assumed — restore
            // jobs share this list (kind=account_restore) and were being
            // labelled "Account Backup", which is exactly what the
            // reporter flagged.
            title: "Type",
            dataIndex: "content",
            render: (_: unknown, row: MyBackup) => (
              <Tag color={backupTypeColor(row.kind ?? "account_backup", row.content)}>
                {backupTypeLabel(row.kind ?? "account_backup", row.content)}
              </Tag>
            ),
          },
          {
            // A "partial" backup completed but a stage (e.g. the home dir)
            // failed — surface the reason so a tenant doesn't restore an
            // incomplete backup thinking it is whole (GH #454).
            title: "Status",
            dataIndex: "status",
            render: (s: string, row: MyBackup) => (
              <Space size={4}>
                <BackupStatusTag status={s} />
                {row.delete_pending && <BackupDeletingTag />}
                {row.error_text && (
                  <Tooltip title={row.error_text}>
                    <WarningOutlined style={{ color: "#faad14" }} />
                  </Tooltip>
                )}
              </Space>
            ),
          },
          {
            title: "Size",
            dataIndex: "bytes_total",
            // GH #1044: a restore has no artifact size — the 0 read as noise.
            render: (n: number, row: MyBackup) => (isRestoreRow(row) ? "—" : formatBytes(n)),
          },
          {
            title: "Actions",
            key: "actions",
            render: (_, row) => {
              // JAB-332: the same eligibility matrix the admin page uses. The
              // tenant payload carries no snapshot_id, so it leaves `snapshot`
              // at its default "unknown" — the server still hard-rejects a
              // snapshotless job (422), so Download stays visible for a
              // succeeded/partial row and defers that one case to the backend.
              const restore = isRestoreRow(row);
              const shared = backupArtifactActions(
                // Default kind mirrors the Type column (a row may omit kind;
                // it is an account backup). canRestore needs kind === account_backup.
                backupArtifactEligibility({
                  status: row.status,
                  kind: row.kind ?? "account_backup",
                  deletePending: row.delete_pending,
                }),
                {
                  download: { preparing: dl.preparingId === row.id, onClick: () => dl.start(row.id) },
                  restore: { icon: <ReloadOutlined />, onClick: () => setRestoreId(row.id) },
                  delete: {
                    icon: <DeleteOutlined />,
                    label: restore ? "Remove" : "Delete",
                    onClick: () => handleDelete(row.id),
                    // A restore row owns no snapshots — deleting it only clears
                    // the history entry; say that instead of the backup copy.
                    confirm: restore
                      ? { title: "Remove this restore from the list?", description: "This clears the restore entry from your history. It does not undo the restore or touch any backup.", okText: "Remove" }
                      : { title: "Delete this backup?", description: "This marks the backup for deletion. Its snapshots are removed from the repository shortly after, and this cannot be undone.", okText: "Delete" },
                  },
                },
              );
              const cancel: RowAction = {
                key: "cancel",
                label: "Cancel",
                icon: <CloseOutlined />,
                danger: true,
                hidden: (row.status !== "running" && row.status !== "queued") || restore,
                onClick: () => handleCancel(row.id),
                confirm: { title: "Stop this backup?", description: "The backup stops and is marked cancelled. Stopping can take a few seconds.", okText: "Stop backup" },
              };
              return <RowActions actions={[cancel, shared.download, shared.restore, shared.delete]} />;
            },
          },
        ]}
      />
      <div style={{ marginTop: 20 }}>
        <Typography.Text strong>Backup exclusions</Typography.Text>
        <Typography.Paragraph type="secondary" style={{ marginTop: 4, marginBottom: 8 }}>
          Paths to skip in your backups — one pattern per line (restic exclude
          syntax). Ideal for regenerable directories, e.g. <code>cache/</code>,{" "}
          <code>node_modules/</code>, <code>vendor/</code>, <code>*.log</code>.
          Saved to <code>~/.backupignore</code> and applied to every backup of
          your account.
        </Typography.Paragraph>
        <Input.TextArea
          rows={5}
          value={exclusions}
          onChange={(e) => {
            setExclusions(e.target.value);
            setExclDirty(true);
          }}
          placeholder={"cache/\nnode_modules/\nvendor/\n*.log"}
          disabled={exclQuery.isLoading}
          style={{ fontFamily: "monospace" }}
        />
        <div style={{ marginTop: 8 }}>
          <Button
            icon={<SaveOutlined />}
            loading={savingExcl}
            disabled={!exclDirty}
            onClick={handleSaveExclusions}
          >
            Save exclusions
          </Button>
        </div>
      </div>
      <RestoreDrawer
        backupId={restoreId}
        open={restoreId !== null}
        onClose={() => setRestoreId(null)}
      />
      {restoreUploadOpen && (
        <RestoreFromUploadDrawer
          ownerMode
          open={restoreUploadOpen}
          onClose={() => setRestoreUploadOpen(false)}
        />
      )}
    </Card>
  );
};
