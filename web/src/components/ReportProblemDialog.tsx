import { useEffect, useState, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { downloadSupportBundle, getSupportReport, type SupportReport } from "../lib/api";
import { TextInput } from "../lib/astryx";
import { issueForm, MAX_ISSUE_TEXT } from "../lib/issueForm";
import { t, tRich } from "../i18n";
import { CopyButton } from "./CopyButton";
import { Dialog } from "./Dialog";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";

/**
 * Report a problem: saves the bug report bundle (versions, the system checks,
 * the configuration and the end of the logs, redacted; with a task, its runs
 * and timeline) and opens the project's issue form with the environment
 * filled in. Nothing is sent: the person downloads the zip, reads it and
 * attaches it to the issue they submit. On Delta Agent's public tracker the
 * dialog says that anyone can read the issue. A description too long for the
 * form's link is left out of it and offered to copy; without a tracker the
 * report's whole text is.
 */
export function ReportProblemDialog({
  open,
  taskId,
  onClose,
}: {
  open: boolean;
  /** The task the dialog was opened from; its timeline may go in the bundle. */
  taskId?: string;
  onClose: () => void;
}): ReactNode {
  const [report, setReport] = useState<SupportReport | null>(null);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [title, setTitle] = useState("");
  const [what, setWhat] = useState("");
  const [withTask, setWithTask] = useState(true);
  const [withMessages, setWithMessages] = useState(false);
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState("");
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    setReport(null);
    setLoadError(null);
    setTitle("");
    setWhat("");
    setWithTask(true);
    setWithMessages(false);
    setSaved("");
    setError(null);
    getSupportReport(controller.signal)
      .then(setReport)
      .catch((failure) => {
        if (!controller.signal.aborted) setLoadError(failure);
      });
    return () => controller.abort();
  }, [open, taskId]);

  const includeTask = Boolean(taskId) && withTask;

  const download = async () => {
    setBusy(true);
    setError(null);
    try {
      const name = await downloadSupportBundle({
        task: includeTask ? taskId : undefined,
        messages: includeTask && withMessages,
      });
      setSaved(name);
    } catch (failure) {
      setError(failure);
    } finally {
      setBusy(false);
    }
  };

  // The issue is for the project's maintainers: its text is English, like
  // the summary the server writes.
  const bodyWith = (description: string) => [
    "**What happened**",
    "",
    description,
    "",
    report?.summary.trim() ?? "",
    "",
    saved
      ? `Bundle: \`${saved}\` (attached).`
      : "Bundle: the zip Report a problem (or `delta-agent bug-report`) saves, attached.",
    "",
  ].join("\n");
  const description = what.trim();
  const body = bodyWith(description || "_What you did, what you expected, and what happened instead._");
  const issueTitle = title.trim();
  const fullText = issueTitle ? `${issueTitle}\n\n${body}` : body;
  const { url: formUrl, missing } = issueForm(
    report?.issue_url ?? "",
    issueTitle,
    body,
    bodyWith("_The description was too long for the link. Copy it in Report a problem and paste it here._"),
  );

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={t("reportProblem.title")}
      description={t("reportProblem.description", { form: formUrl ? "yes" : "no" })}
      width={640}
      className="report-problem"
      footer={
        <>
          <Button label={t("common.close")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={t("reportProblem.download")}
            variant={saved && formUrl ? "secondary" : "primary"}
            icon={<Icon name="arrow-down" size={13} />}
            isLoading={busy}
            onClick={() => void download()}
          />
          {formUrl ? (
            <Button
              label={t("reportProblem.openForm")}
              variant={saved ? "primary" : "secondary"}
              icon={<Icon name="external" size={13} />}
              href={formUrl}
              target="_blank"
              rel="noreferrer noopener"
              tooltip={saved ? undefined : t("reportProblem.openForm.first")}
            />
          ) : null}
        </>
      }
    >
      <VStack gap={4}>
        {/* First, so a phone shows it before the button that opens the form. */}
        {formUrl && report?.issue_public ? (
          <Banner status="warning" title={t("reportProblem.public")} />
        ) : null}

        <TextInput
          label={t("reportProblem.field.title")}
          description={t("reportProblem.field.title.description")}
          hasAutoFocus
          maxLength={200}
          value={title}
          onChange={setTitle}
        />
        <TextArea
          label={t("reportProblem.field.what")}
          description={t("reportProblem.field.what.description")}
          placeholder={t("reportProblem.field.what.placeholder")}
          rows={5}
          value={what}
          onChange={setWhat}
        />
        {missing !== "none" ? (
          <div className="report-problem__text" role="status">
            <div className="report-problem__text-head">
              <span className="form-label">{t("reportProblem.long.label")}</span>
              <CopyButton
                value={missing === "all" ? fullText : description}
                label={t("reportProblem.long.copy", { missing })}
                withText
              />
            </div>
            <p className="settings-note">
              {t("reportProblem.long", { missing, file: body.length > MAX_ISSUE_TEXT ? "yes" : "no", max: MAX_ISSUE_TEXT })}
            </p>
          </div>
        ) : null}

        <div className="report-problem__bundle">
          <p className="settings-note">{t("reportProblem.holds")}</p>
          {taskId ? (
            <VStack gap={2}>
              <CheckboxInput
                size="sm"
                label={t("reportProblem.task", { id: taskId })}
                description={t("reportProblem.task.description")}
                value={withTask}
                onChange={(checked) => {
                  setWithTask(checked);
                  if (!checked) setWithMessages(false);
                }}
                isDisabled={busy}
                className="checkbox-row"
              />
              <CheckboxInput
                size="sm"
                label={t("reportProblem.messages")}
                description={t("reportProblem.messages.description")}
                value={withMessages}
                onChange={setWithMessages}
                isDisabled={busy || !withTask}
                className="checkbox-row report-problem__nested"
              />
            </VStack>
          ) : (
            <p className="settings-note">{t("reportProblem.task.fromTask")}</p>
          )}
          <p className="settings-note">
            {tRich("reportProblem.cli", { code: (text) => <code className="code-inline">{text}</code> })}
          </p>
        </div>

        {saved ? (
          <div className="inline-banner report-problem__saved" role="status">
            <Icon name="check" size={14} />
            <span>
              {formUrl ? t("reportProblem.saved.form", { name: saved }) : t("reportProblem.saved", { name: saved })}
            </span>
          </div>
        ) : null}

        {report && !formUrl ? (
          <div className="report-problem__text">
            <div className="report-problem__text-head">
              <span className="form-label">{t("reportProblem.copy.label")}</span>
              <CopyButton value={fullText} label={t("reportProblem.copy")} />
            </div>
            <p className="settings-note">
              {tRich("reportProblem.copy.noTracker", { code: (text) => <code className="code-inline">{text}</code> })}
            </p>
            <pre className="report-problem__preview">{body}</pre>
          </div>
        ) : null}

        {loadError ? (
          <div className="form-error-banner" role="alert">
            <ErrorText error={loadError} />
          </div>
        ) : null}
        {error ? (
          <div className="form-error-banner" role="alert">
            <ErrorText error={error} />
          </div>
        ) : null}
      </VStack>
    </Dialog>
  );
}
