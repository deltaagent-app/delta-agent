import { PlainButton } from "../lib/astryx";
import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import {
  createIssue,
  errorMessage,
  listIssueLabels,
  listIssues,
  type IssueDetail,
  type IssuePriority,
  type IssueStatus,
  userName,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { usePeople, useViewer } from "../lib/viewer";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import {
  issueHref,
  issueStatusLabel,
  isClosedStatus,
  parseLabels,
  PRIORITY_CHOICES,
  priorityLabel,
  type NewIssueDefaults,
} from "../lib/issues";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { KeyHint } from "./KeyHint";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";
import { TextInput } from "../lib/astryx";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";

const CREATE_STATUSES: IssueStatus[] = ["backlog", "todo", "in_progress", "in_review", "done", "deferred"];

/**
 * Write an issue down: a title is enough. Everything else is optional and can
 * change later. "Create more" keeps the dialog open for a run of issues.
 */
export function NewIssueDialog({
  open,
  defaults,
  onClose,
  onCreated,
}: {
  open: boolean;
  defaults?: NewIssueDefaults;
  onClose: () => void;
  onCreated?: (issue: IssueDetail) => void;
}): ReactNode {
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [status, setStatus] = useState<IssueStatus>("backlog");
  const [priority, setPriority] = useState<IssuePriority>(0);
  const [assignee, setAssignee] = useState("");
  // "me" is the reader; the server stores it as their account.
  const viewerId = useViewer().user?.id;
  const people = usePeople().filter((person) => person.id !== viewerId);
  const [labels, setLabels] = useState<string[]>([]);
  const [labelDraft, setLabelDraft] = useState("");
  const [parentId, setParentId] = useState("");
  const [createMore, setCreateMore] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [titleError, setTitleError] = useState<string | null>(null);
  const titleRef = useRef<HTMLInputElement | null>(null);

  const labelsApi = useApi((signal) => listIssueLabels(signal), [open], { enabled: open });
  const parentsApi = useApi((signal) => listIssues({}, signal), [open], { enabled: open });

  useEffect(() => {
    if (!open) return;
    setTitle("");
    setDescription("");
    setStatus(defaults?.status && defaults.status !== "triage" ? defaults.status : "backlog");
    setPriority(defaults?.priority ?? 0);
    setAssignee(defaults?.assignee ?? "");
    setLabels(defaults?.labels ?? []);
    setLabelDraft("");
    setParentId(defaults?.parent_id ?? "");
    setError(null);
    setTitleError(null);
    // Reset when the dialog opens; defaults are read at that moment.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const parents = useMemo(
    () =>
      (parentsApi.data?.issues ?? [])
        .filter((issue) => !isClosedStatus(issue.status) && issue.status !== "triage")
        .sort((a, b) => b.number - a.number),
    [parentsApi.data],
  );
  const suggestions = (labelsApi.data?.labels ?? [])
    .map((label) => label.name)
    .filter((name) => !labels.some((label) => label.toLowerCase() === name.toLowerCase()))
    .slice(0, 10);
  const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/i.test(navigator.platform);

  const submit = async () => {
    if (busy) return;
    const trimmed = title.trim();
    if (!trimmed) {
      setTitleError(t("newIssueDialog.error.title"));
      titleRef.current?.focus();
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const issue = await createIssue({
        title: trimmed,
        description: description.trim() ? description : undefined,
        status,
        priority,
        labels: parseLabels(labelDraft, labels),
        assignee,
        parent_id: parentId || undefined,
      });
      toast.success(t("newIssueDialog.toast.created", { identifier: issue.identifier }), {
        to: issueHref(issue),
        label: t("common.open"),
      });
      onCreated?.(issue);
      if (createMore) {
        setTitle("");
        setDescription("");
        setLabelDraft("");
        titleRef.current?.focus();
      } else {
        onClose();
      }
    } catch (createError) {
      setError(errorMessage(createError));
    } finally {
      setBusy(false);
    }
  };

  const submitOnModEnter = (event: KeyboardEvent) => {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      void submit();
    }
  };

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={t("newIssueDialog.title")}
      description={t("newIssueDialog.description")}
      width={640}
      className="new-issue"
      footer={
        <>
          <CheckboxInput
            size="sm"
            label={t("newIssueDialog.createMore")}
            value={createMore}
            onChange={(checked) => setCreateMore(checked)}
            className="checkbox-row new-issue__more"
          />
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.creating") : t("newIssueDialog.create")}
            variant="primary"
            type="submit"
            form="new-issue-form"
            isDisabled={busy}
            aria-busy={busy}
          >
            {busy ? t("common.creating") : t("newIssueDialog.create")}
            {busy ? null : <KeyHint>{isMac ? "⌘↵" : "Ctrl ↵"}</KeyHint>}
          </Button>
        </>
      }
    >
      <form
        id="new-issue-form"
        onSubmit={(event) => {
          event.preventDefault();
          void submit();
        }}
        onKeyDown={submitOnModEnter}
      >
        <VStack gap={4}>
          <TextInput
            ref={titleRef}
            label={t("common.field.title")}
            isRequired
            hasAutoFocus
            controlClassName="new-issue__title"
            value={title}
            maxLength={200}
            placeholder={t("newIssueDialog.title.placeholder")}
            onChange={(value) => {
              setTitle(value.replace(/\n/g, " "));
              setTitleError(null);
            }}
            status={titleError ? { type: "error", message: titleError } : undefined}
          />

          <TextArea
            label={t("common.field.description")}
            description={t("newIssueDialog.description.hint")}
            isOptional
            controlClassName="new-issue__description"
            value={description}
            rows={6}
            placeholder={t("newIssueDialog.description.placeholder")}
            onChange={(value) => setDescription(value)}
          />

          <div className="new-issue__grid field-row">
            <Selector
              label={t("newIssueDialog.status")}
              value={status}
              onChange={(value) => setStatus(value as IssueStatus)}
              options={CREATE_STATUSES.map((value) => ({ value, label: issueStatusLabel(value) }))}
            />
            <Selector
              label={t("newIssueDialog.priority")}
              value={String(priority)}
              onChange={(value) => setPriority(Number(value) as IssuePriority)}
              options={PRIORITY_CHOICES.map((value) => ({ value: String(value), label: priorityLabel(value) }))}
            />
            <Selector
              label={t("newIssueDialog.assignee")}
              value={assignee}
              onChange={(value) => setAssignee(value)}
              options={[
                { value: "", label: t("newIssueDialog.assignee.none") },
                { value: "me", label: t("newIssueDialog.assignee.me") },
                ...people.map((person) => ({ value: person.id, label: userName(person) })),
              ]}
            />
            <Selector
              label={t("newIssueDialog.parent")}
              value={parentId}
              onChange={(value) => setParentId(value)}
              options={[
                { value: "", label: t("newIssueDialog.parent.none") },
                ...parents.map((issue) => ({ value: issue.id, label: `${issue.identifier} · ${issue.title}` })),
                ...(parentId && !parents.some((issue) => issue.id === parentId) ? [{ value: parentId, label: parentId }] : []),
              ]}
            />
          </div>

          <div className="form-field">
            {/* The field's own label is hidden: it sits in the well among the chips. */}
            <span className="form-label" aria-hidden="true">
              {t("newIssueDialog.labels.label")}{" "}
              <span className="form-optional">{t("newIssueDialog.labels.hint")}</span>
            </span>
            <div className="new-issue__labels">
              {labels.map((label) => (
                <PlainButton
                  key={label}
                  className="issue-label issue-label--removable"
                  onClick={() => setLabels((current) => current.filter((item) => item !== label))}
                  aria-label={t("newIssueDialog.labels.remove", { label })}
                  tooltip={t("common.remove")}
                >
                  {label}
                  <Icon name="close" size={10} />
                </PlainButton>
              ))}
              <TextInput
                label={t("newIssueDialog.labels.input")}
                isLabelHidden
                containerClassName="new-issue__label-field"
                controlClassName="new-issue__label-input"
                value={labelDraft}
                placeholder={
                  labels.length ? t("newIssueDialog.labels.addAnother") : t("newIssueDialog.labels.example")
                }
                onChange={(value) => setLabelDraft(value)}
                onKeyDown={(event) => {
                  if (event.key === "Enter" && !(event.metaKey || event.ctrlKey) && labelDraft.trim()) {
                    event.preventDefault();
                    setLabels((current) => parseLabels(labelDraft, current));
                    setLabelDraft("");
                  } else if (event.key === "Backspace" && !labelDraft && labels.length) {
                    setLabels((current) => current.slice(0, -1));
                  }
                }}
              />
            </div>
            {suggestions.length ? (
              <div className="new-issue__suggestions" aria-label={t("newIssueDialog.labels.inUse")}>
                {suggestions.map((name) => (
                  <PlainButton
                    key={name}
                    className="issue-label issue-label--suggest"
                    onClick={() => setLabels((current) => parseLabels(name, current))}
                  >
                    {t("newIssueDialog.labels.suggest", { name })}
                  </PlainButton>
                ))}
              </div>
            ) : null}
          </div>

          {error ? (
            <div className="form-error-banner" role="alert">
              <Icon name="warning" size={14} />
              {error}
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
