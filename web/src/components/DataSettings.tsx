import { useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import {
  Table,
  TableBody,
  TableCell,
  TableHeader,
  TableHeaderCell,
  TableRow,
} from "@astryxdesign/core/Table";
import {
  backupDownloadUrl,
  createBackup,
  deleteBackup,
  errorMessage,
  exportDownloadUrl,
  isMockMode,
  listBackups,
  type Backup,
  type BackupList,
} from "../lib/api";
import { formatBytes } from "../lib/artifacts";
import { formatDateTime, formatRelative, formatShare } from "../lib/format";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { useNow } from "../hooks/useNow";
import { toast } from "../hooks/useToasts";
import { ConfirmDialog } from "./ConfirmDialog";
import { CopyButton } from "./CopyButton";
import { Icon } from "./Icon";
import { SkeletonRows } from "./Skeleton";
import { ErrorText } from "./ErrorText";

/** Start a download of an attachment the session cookie opens. */
function download(url: string): void {
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = "";
  anchor.rel = "noopener";
  anchor.click();
}

/** The command that restores one backup, as the operator would type it. */
export function restoreCommand(backup: Pick<Backup, "path">): string {
  return `delta-agent restore ${shellQuote(backup.path)}`;
}

function shellQuote(value: string): string {
  return /^[\w@%+=:,./-]+$/.test(value) ? value : `'${value.replace(/'/g, `'\\''`)}'`;
}

function kindLabel(backup: Backup): string {
  switch (backup.kind) {
    case "manual":
      return t("dataSettings.kind.manual");
    case "migration":
      return backup.migrated_to
        ? t("dataSettings.kind.migrationTo", { from: backup.schema_version, to: backup.migrated_to })
        : t("dataSettings.kind.migration");
    case "restore":
      return t("dataSettings.kind.restore");
    case "daily":
      return t("dataSettings.kind.daily");
    case "weekly":
      return t("dataSettings.kind.weekly");
    default:
      return t("dataSettings.kind.other");
  }
}

/**
 * "Back up now" for a dialog about to delete data: writes a copy and says
 * where, so the undo exists before the confirm.
 */
export function BackUpNowInline(): ReactNode {
  const [busy, setBusy] = useState(false);
  const [made, setMade] = useState<Backup | null>(null);
  const [error, setError] = useState<string | null>(null);
  const run = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      setMade(await createBackup());
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="backup-inline">
      <Button
        label={made ? t("dataSettings.backUpAgain") : t("dataSettings.backUpNow")}
        size="sm"
        isLoading={busy}
        onClick={() => void run()}
      />
      <span className="backup-inline__status" role="status">
        {error ? (
          <span className="backup-inline__error">{t("dataSettings.error.backup", { error })}</span>
        ) : made ? (
          <>
            {tRich("dataSettings.written", {
              path: <span className="mono">{made.path}</span>,
              size: formatBytes(made.bytes),
            })}
          </>
        ) : null}
      </span>
    </div>
  );
}

/**
 * Settings › Data: the backup directory, "Back up now", the JSON export and
 * how to restore. Restoring itself is a terminal command: the server holds
 * the database open, so it cannot replace it from here.
 */
export function DataSettings(): ReactNode {
  const api = useApi((signal) => listBackups(signal), []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<Backup | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const mock = isMockMode();
  const list = api.data;

  const backUpNow = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      const made = await createBackup();
      toast.success(t("dataSettings.toast.written", { name: made.name, size: formatBytes(made.bytes) }));
      api.refresh();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const confirmDelete = async () => {
    if (!deleting || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteBackup(deleting.name);
      toast.success(t("dataSettings.toast.deleted", { name: deleting.name }));
      setDeleting(null);
      api.refresh();
    } catch (err) {
      setDeleteError(errorMessage(err));
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <section className="settings-panel" id="data" aria-labelledby="settings-data">
      <div className="settings-panel__head">
        <h2 className="settings-panel__title" id="settings-data" tabIndex={-1}>
          {t("dataSettings.title")}
        </h2>
        <span className="settings-panel__tag">{t("dataSettings.tag")}</span>
      </div>

      {list ? <DataRows list={list} /> : null}

      <div className="settings-auth-actions data-actions">
        <p className="settings-toggle-hint">
          {t("dataSettings.hint")}
        </p>
        <div className="data-actions__buttons">
          <Button
            label={t("dataSettings.export")}
            variant="ghost"
            size="sm"
            icon={<Icon name="arrow-down" size={13} />}
            isDisabled={mock}
            tooltip={mock ? t("dataSettings.mockUnavailable") : undefined}
            onClick={() => download(exportDownloadUrl())}
          />
          <Button
            label={busy ? t("dataSettings.backingUp") : t("dataSettings.backUpNow")}
            variant="primary"
            size="sm"
            isLoading={busy}
            onClick={() => void backUpNow()}
          />
        </div>
      </div>
      {error ? (
        <div className="inline-banner inline-banner--error" role="alert">
          <Icon name="warning" size={14} />
          <span>{t("dataSettings.error.backup", { error })}</span>
        </div>
      ) : null}

      <h3 className="settings-subhead" id="settings-backups">
        {t("dataSettings.backups.title")}
      </h3>
      {api.error && !list ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("dataSettings.error.list", { error: <ErrorText error={api.error} /> })}</span>
        </div>
      ) : !list ? (
        <SkeletonRows rows={3} height={30} />
      ) : list.backups.length === 0 ? (
        <p className="settings-empty">
          {t("dataSettings.backups.empty")}
        </p>
      ) : (
        <BackupTable
          backups={list.backups}
          mock={mock}
          onDelete={(backup) => {
            setDeleteError(null);
            setDeleting(backup);
          }}
        />
      )}

      <h3 className="settings-subhead" id="settings-restore">
        {t("dataSettings.restore.title")}
      </h3>
      <ol className="data-steps">
        <li>{t("dataSettings.restore.step1")}</li>
        <li>
          {tRich("dataSettings.restore.step2", {
            code: (chunks) => <code className="code-inline">{chunks}</code>,
          })}
        </li>
        <li>
          {tRich("dataSettings.restore.step3", {
            hasKey: list?.secrets_key ? "yes" : "no",
            key: <span className="mono">{list?.secrets_key}</span>,
          })}
        </li>
        <li>{t("dataSettings.restore.step4")}</li>
      </ol>
      <p className="settings-note">
        {t("dataSettings.restore.note")}
      </p>

      <ConfirmDialog
        open={deleting !== null}
        title={t("dataSettings.delete.title", { name: deleting?.name ?? "" })}
        description={t("dataSettings.delete.body")}
        confirmLabel={t("dataSettings.delete.confirm")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!deleteBusy) setDeleting(null);
        }}
      />
    </section>
  );
}

function DataRows({ list }: { list: BackupList }): ReactNode {
  const keep = list.keep_migration_backups;
  const keepManual = list.keep_manual_backups;
  const daily = list.keep_daily_backups;
  const weekly = list.keep_weekly_backups;
  const scheduled = list.backup_time !== "" && (daily > 0 || weekly > 0);
  return (
    <dl className="settings-rows">
      <div className="settings-row">
        <dt>{t("dataSettings.rows.database")}</dt>
        <dd className="settings-row__stack">
          <span className="mono settings-truncate" title={list.db}>
            {list.db}
          </span>
          <CopyButton value={list.db} label={t("dataSettings.rows.copyDatabase")} />
          <span className="settings-note-inline data-schema">{t("dataSettings.rows.schema", { version: list.schema_version })}</span>
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("dataSettings.rows.folder")}</dt>
        <dd className="settings-row__stack">
          <span className="mono settings-truncate" title={list.dir}>
            {list.dir}
          </span>
          <CopyButton value={list.dir} label={t("dataSettings.rows.copyFolder")} />
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("dataSettings.rows.freeSpace")}</dt>
        <dd>
          {list.db_free_bytes > 0
            ? tRich("dataSettings.rows.freeSpaceValue", {
              size: formatBytes(list.db_free_bytes),
              total: formatBytes(list.db_bytes),
              share: formatShare(list.db_free_bytes, list.db_bytes),
              code: (chunks) => <code className="code-inline">{chunks}</code>,
            })
            : t("dataSettings.rows.freeSpaceNone")}
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("dataSettings.rows.schedule")}</dt>
        <dd>
          {scheduled
            ? (daily > 0
              ? t("dataSettings.rows.scheduleOn", { time: list.backup_time })
              : t("dataSettings.rows.scheduleWeekly", { time: list.backup_time }))
            : t("dataSettings.rows.scheduleOff")}
          <code className="settings-note-inline">[storage] backup_time = {JSON.stringify(list.backup_time)}</code>
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("dataSettings.rows.keepScheduled")}</dt>
        <dd>
          {scheduled
            ? t("dataSettings.rows.keepScheduledCounts", { daily, weekly })
            : t("dataSettings.rows.scheduleOff")}
          <code className="settings-note-inline">[storage] daily_backups = {daily} · weekly_backups = {weekly}</code>
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("dataSettings.rows.nextBackup")}</dt>
        <dd>
          {list.next_backup_at
            ? (
              <time dateTime={list.next_backup_at} title={formatDateTime(list.next_backup_at)}>
                {formatDateTime(list.next_backup_at)}
              </time>
            )
            : t("dataSettings.rows.nextBackupOff")}
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("dataSettings.rows.beforeUpgrades")}</dt>
        <dd>
          {keep > 0
            ? t("dataSettings.rows.keep", { count: keep })
            : t("dataSettings.rows.keepOff")}
          <code className="settings-note-inline">[storage] migration_backups = {keep}</code>
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("dataSettings.rows.manual")}</dt>
        <dd>
          {keepManual > 0
            ? t("dataSettings.rows.keepManual", { count: keepManual })
            : t("dataSettings.rows.keepManualAll")}
          <code className="settings-note-inline">[storage] manual_backups = {keepManual}</code>
        </dd>
      </div>
    </dl>
  );
}

function BackupTable({
  backups,
  mock,
  onDelete,
}: {
  backups: Backup[];
  mock: boolean;
  onDelete: (backup: Backup) => void;
}): ReactNode {
  const now = useNow(60_000);
  return (
    <div className="webhook-log__scroll">
      <Table className="webhook-log__table backup-table" density="compact" aria-label={t("dataSettings.table.label")}>
        <TableHeader>
          <TableRow isHeaderRow>
            <TableHeaderCell scope="col">{t("dataSettings.table.taken")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("dataSettings.table.file")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("dataSettings.table.kind")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("dataSettings.table.schema")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("dataSettings.table.size")}</TableHeaderCell>
            <TableHeaderCell scope="col">
              <span className="sr-only">{t("dataSettings.table.actions")}</span>
            </TableHeaderCell>
          </TableRow>
        </TableHeader>
        <TableBody>
          {backups.map((b) => (
            <TableRow key={b.name} className="backup-row" data-restorable={b.restorable}>
              <TableCell data-label={t("dataSettings.table.taken")}>
                <time dateTime={b.modified_at} title={formatDateTime(b.modified_at)}>
                  {formatRelative(b.modified_at, now)}
                </time>
              </TableCell>
              <TableCell data-label={t("dataSettings.table.file")} className="backup-row__file">
                <span className="mono backup-row__name" title={b.path}>
                  {b.name}
                </span>
              </TableCell>
              <TableCell data-label={t("dataSettings.table.kind")}>
                <span className="tag-chip">{kindLabel(b)}</span>
              </TableCell>
              <TableCell data-label={t("dataSettings.table.schema")} className="mono">
                {b.error ? (
                  <span className="backup-row__problem" title={b.error}>
                    {t("dataSettings.table.unreadable")}
                  </span>
                ) : b.restorable ? (
                  b.schema_version
                ) : (
                  <span className="backup-row__problem" title={t("dataSettings.table.tooNewTitle")}>
                    {t("dataSettings.table.tooNew", { version: b.schema_version })}
                  </span>
                )}
              </TableCell>
              <TableCell data-label={t("dataSettings.table.size")} className="mono">
                {formatBytes(b.bytes)}
              </TableCell>
              <TableCell className="webhook-row__action backup-row__actions">
                {b.restorable ? (
                  <CopyButton value={restoreCommand(b)} label={t("dataSettings.table.copyRestore", { name: b.name })} />
                ) : null}
                <Button
                  label={t("dataSettings.table.download", { name: b.name })}
                  variant="ghost"
                  size="sm"
                  isIconOnly
                  icon={<Icon name="arrow-down" size={13} />}
                  tooltip={mock ? t("dataSettings.mockUnavailable") : t("dataSettings.table.downloadTooltip")}
                  isDisabled={mock}
                  onClick={() => download(backupDownloadUrl(b.name))}
                />
                <Button
                  label={t("dataSettings.table.delete", { name: b.name })}
                  variant="ghost"
                  size="sm"
                  isIconOnly
                  icon={<Icon name="trash" size={13} />}
                  tooltip={t("dataSettings.table.deleteTooltip")}
                  onClick={() => onDelete(b)}
                />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}
