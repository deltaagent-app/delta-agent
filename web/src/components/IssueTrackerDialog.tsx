import { isAdmin, useRoleRestriction, useViewer } from "../lib/viewer";
import { useEffect, useId, useMemo, useState, type ReactNode } from "react";
import {
  deleteIssueTracker,
  errorMessage,
  getIssueTracker,
  listSecrets,
  saveIssueTracker,
  syncIssueTracker,
  testIssueTracker,
  type IssueTrackerProvider,
  type IssueTrackerView,
} from "../lib/api";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { formatList, formatRelative } from "../lib/format";
import { trackerName, trackerRepoHelp } from "../lib/issueTracker";
import { Link } from "../lib/router";
import { ConfirmDialog } from "./ConfirmDialog";
import { Dialog } from "./Dialog";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "../lib/astryx";
import { ErrorText } from "./ErrorText";

type ImportStatus = "triage" | "backlog" | "todo";

/**
 * Links the project's issues to GitHub Issues, GitLab issues, Linear or Jira Cloud. The
 * token is a secret named here, never typed in; GitHub and GitLab may borrow
 * the gh or glab login instead.
 */
export function IssueTrackerDialog({
  open,
  onClose,
  onChanged,
}: {
  open: boolean;
  onClose: () => void;
  onChanged?: (view: IssueTrackerView) => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const restriction = useRoleRestriction("admin");
  const formId = useId();
  const trackerApi = useApi((signal) => getIssueTracker(signal), [open], { enabled: open });
  const secretsApi = useApi((signal) => listSecrets(signal), [open], { enabled: open });
  const current = trackerApi.data?.tracker ?? null;

  const [provider, setProvider] = useState<IssueTrackerProvider>("github");
  const [repo, setRepo] = useState("");
  const [baseURL, setBaseURL] = useState("");
  const [tokenSecret, setTokenSecret] = useState("");
  const [importOn, setImportOn] = useState(true);
  const [importStatus, setImportStatus] = useState<ImportStatus>("backlog");
  const [exportOn, setExportOn] = useState(false);
  const [enabled, setEnabled] = useState(true);
  const [busy, setBusy] = useState<null | "save" | "test" | "sync" | "remove">(null);
  const [error, setError] = useState<string | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const [removeOpen, setRemoveOpen] = useState(false);

  useEffect(() => {
    if (!open) return;
    setError(null);
    setNote(null);
    setProvider(current?.provider ?? "github");
    setRepo(current?.repo ?? "");
    setBaseURL(current?.base_url ?? "");
    setTokenSecret(current?.token_secret ?? "");
    setImportOn(current?.import ?? true);
    setImportStatus(current?.import_status ?? "backlog");
    setExportOn(current?.export ?? false);
    setEnabled(current?.enabled ?? true);
  }, [open, current]);

  const secretNames = useMemo(() => {
    const names = new Set<string>();
    for (const secret of secretsApi.data?.secrets ?? []) names.add(secret.name);
    for (const secret of secretsApi.data?.shared ?? []) names.add(secret.name);
    if (tokenSecret) names.add(tokenSecret);
    return [...names].sort((a, b) => a.localeCompare(b));
  }, [secretsApi.data, tokenSecret]);

  const help = trackerRepoHelp(provider);
  const cliName = provider === "github" ? "gh" : provider === "gitlab" ? "glab" : null;

  const save = async (): Promise<boolean> => {
    setBusy("save");
    setError(null);
    setNote(null);
    try {
      const view = await saveIssueTracker({
        provider,
        repo: repo.trim(),
        base_url: provider === "linear" ? "" : baseURL.trim(),
        token_secret: tokenSecret,
        import: importOn,
        import_status: importStatus,
        export: exportOn,
        enabled,
      });
      trackerApi.setData(view);
      onChanged?.(view);
      toast.success(t("issueTrackerDialog.toast.linked", { tracker: trackerName(provider), repo: view.tracker?.repo ?? "" }));
      return true;
    } catch (err) {
      setError(errorMessage(err));
      return false;
    } finally {
      setBusy(null);
    }
  };

  const test = async () => {
    setBusy("test");
    setError(null);
    setNote(null);
    try {
      const check = await testIssueTracker();
      if (check.ok)
        setNote(
          t("issueTrackerDialog.test.answered", {
            tracker: trackerName(current?.provider),
            via: check.auth === "secret" ? "secret" : check.auth ? "login" : "none",
            auth: check.auth ?? "",
          }),
        );
      else setError(check.error ?? t("issueTrackerDialog.test.noAnswer"));
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  const sync = async () => {
    setBusy("sync");
    setError(null);
    setNote(null);
    try {
      const res = await syncIssueTracker();
      const parts = [
        res.imported ? t("issueTrackerDialog.sync.imported", { count: res.imported }) : "",
        res.updated ? t("issueTrackerDialog.sync.updated", { count: res.updated }) : "",
        res.pushed ? t("issueTrackerDialog.sync.sent", { count: res.pushed }) : "",
        res.comments ? t("issueTrackerDialog.sync.comments", { count: res.comments }) : "",
      ].filter(Boolean);
      setNote(
        parts.length
          ? t("issueTrackerDialog.sync.done", { parts: formatList(parts, { type: "unit" }) })
          : t("issueTrackerDialog.sync.nothing"),
      );
      if (res.errors.length) setError(res.errors.join("\n"));
      trackerApi.refresh();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  const remove = async () => {
    setBusy("remove");
    try {
      await deleteIssueTracker();
      toast.success(t("issueTrackerDialog.toast.removed"));
      setRemoveOpen(false);
      const view: IssueTrackerView = {
        project_id: trackerApi.data?.project_id ?? "",
        tracker: null,
        providers: trackerApi.data?.providers ?? ["github", "gitlab", "linear", "jira"],
      };
      trackerApi.setData(view);
      onChanged?.(view);
    } catch (err) {
      setError(errorMessage(err));
      setRemoveOpen(false);
    } finally {
      setBusy(null);
    }
  };

  const retargeting =
    current !== null &&
    (current.provider !== provider ||
      current.repo.toLowerCase() !== repo.trim().toLowerCase() ||
      (current.base_url ?? "") !== (provider === "linear" ? "" : baseURL.trim()));

  return (
    <>
      <Dialog
        open={open && !removeOpen}
        onClose={onClose}
        title={t("issueTrackerDialog.title")}
        description={t("issueTrackerDialog.description")}
        width={600}
        footerNote={
          current?.last_sync_at ? (
            <span className={current.last_error ? "form-error" : undefined}>
              {current.last_error
                ? t("issueTrackerDialog.lastSyncError", {
                    time: formatRelative(current.last_sync_at, Date.now()),
                    error: current.last_error,
                  })
                : t("issueTrackerDialog.lastSync", { time: formatRelative(current.last_sync_at, Date.now()) })}
            </span>
          ) : current ? (
            t("issueTrackerDialog.notSynced")
          ) : undefined
        }
        footer={
          <>
            {current ? (
              <>
                {admin ? <Button label={t("common.remove")} variant="destructive" isDisabled={busy !== null} onClick={() => setRemoveOpen(true)} /> : null}
                <Button label={busy === "test" ? t("issueTrackerDialog.testing") : t("issueTrackerDialog.test")} isDisabled={busy !== null} onClick={() => void test()} />
                <Button
                  label={busy === "sync" ? t("issueTrackerDialog.syncing") : t("issueTrackerDialog.syncNow")}
                  isDisabled={busy !== null || !current.enabled}
                  onClick={() => void sync()}
                />
              </>
            ) : null}
            {admin ? (
              <Button
                label={busy === "save" ? t("common.saving") : current ? t("common.save") : t("issueTrackerDialog.link")}
                variant="primary"
                type="submit"
                form={formId}
                isDisabled={busy !== null || !repo.trim()}
              />
            ) : null}
          </>
        }
      >
        {admin ? (
          <form
            id={formId}
            className="project-form"
            onSubmit={(event) => {
              event.preventDefault();
              void save();
            }}
          >
            <Selector
              label={t("issueTrackerDialog.tracker")}
              value={provider}
              onChange={(value) => {
                if (value !== provider) {
                  setBaseURL("");
                  setTokenSecret("");
                  setProvider(value as IssueTrackerProvider);
                }
              }}
              options={(trackerApi.data?.providers ?? ["github", "gitlab", "linear", "jira"]).map((value) => ({
                value,
                label: trackerName(value),
              }))}
            />
            <TextInput
              label={help.label}
              description={help.hint}
              value={repo}
              onChange={(value) => setRepo(value)}
              placeholder={help.placeholder}
              autoComplete="off"
              hasAutoFocus
            />
            {provider !== "linear" ? (
              <TextInput
                label={t(provider === "jira" ? "issueTrackerDialog.site.label" : "issueTrackerDialog.baseUrl.label")}
                isOptional={provider !== "jira"}
                description={provider === "jira"
                  ? t("issueTrackerDialog.site.hint")
                  : t("issueTrackerDialog.baseUrl.description", { tracker: trackerName(provider) })}
                value={baseURL}
                onChange={(value) => setBaseURL(value)}
                placeholder={provider === "jira" ? "https://example.atlassian.net" : provider === "github" ? "https://github.example.com" : "https://gitlab.example.com"}
                autoComplete="off"
              />
            ) : null}
            <div className="form-field">
              <Selector
                label={t("issueTrackerDialog.token.label")}
                value={tokenSecret}
                onChange={(value) => setTokenSecret(value)}
                options={[
                  ...(cliName ? [{ value: "", label: t("issueTrackerDialog.token.cli", { cli: cliName }) }] : []),
                  ...(!cliName && !tokenSecret ? [{ value: "", label: t("issueTrackerDialog.token.choose") }] : []),
                  ...secretNames.map((name) => ({ value: name, label: t("issueTrackerDialog.token.secret", { name }) })),
                ]}
              />
              <p className="form-hint">
                {tRich(
                  provider === "jira"
                    ? "issueTrackerDialog.token.hintJira"
                    : provider === "linear" ? "issueTrackerDialog.token.hintLinear" : "issueTrackerDialog.token.hint",
                  { link: (chunks) => <Link to="/settings#secrets">{chunks}</Link> },
                )}
              </p>
            </div>
            <CheckboxInput
              size="sm"
              label={t("issueTrackerDialog.import.label")}
              description={t("issueTrackerDialog.import.description")}
              value={importOn}
              onChange={(checked) => setImportOn(checked)}
              className="checkbox-row"
            />
            {importOn && provider !== "linear" ? (
              <Selector
                label={t("issueTrackerDialog.importStatus.label")}
                value={importStatus}
                onChange={(value) => setImportStatus(value as ImportStatus)}
                options={[
                  { value: "triage", label: t("issues.status.triage") },
                  { value: "backlog", label: t("issues.status.backlog") },
                  { value: "todo", label: t("issueTrackerDialog.importStatus.todo") },
                ]}
              />
            ) : null}
            <CheckboxInput
              size="sm"
              label={t("issueTrackerDialog.export.label")}
              description={t("issueTrackerDialog.export.description", { tracker: trackerName(provider) })}
              value={exportOn}
              onChange={(checked) => setExportOn(checked)}
              className="checkbox-row"
            />
            {current ? (
              <CheckboxInput
                size="sm"
                label={t("issueTrackerDialog.enabled.label")}
                description={t("issueTrackerDialog.enabled.description")}
                value={enabled}
                onChange={(checked) => setEnabled(checked)}
                className="checkbox-row"
              />
            ) : null}
            {retargeting ? (
              <p className="form-hint">
                {t("issueTrackerDialog.retarget", { repo: current?.repo })}
              </p>
            ) : null}
          </form>
        ) : current ? (
          <p title={restriction}>{trackerName(current.provider)} · {current.repo}</p>
        ) : null}
        {note ? <p className="form-hint">{note}</p> : null}
        {error ? <p className="form-error-banner"><ErrorText message={error} /></p> : null}
      </Dialog>
      <ConfirmDialog
        open={admin && removeOpen}
        title={t("issueTrackerDialog.remove.title")}
        description={t("issueTrackerDialog.remove.description", { tracker: trackerName(current?.provider) })}
        confirmLabel={t("issueTrackerDialog.remove.confirm")}
        tone="danger"
        busy={busy === "remove"}
        onConfirm={() => void remove()}
        onClose={() => {
          if (busy !== "remove") setRemoveOpen(false);
        }}
      />
    </>
  );
}
