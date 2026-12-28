import {
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import {
  errorMessage,
  listIssueLabels,
  updateIssue,
  type Issue,
  type IssueDetail,
  type IssuePriority,
  type IssueStatus,
  type UpdateIssueInput,
  userName,
} from "../lib/api";
import { t } from "../i18n";
import { usePeople, useViewer } from "../lib/viewer";
import { formatNumber } from "../lib/format";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import {
  issueStatusLabel,
  parseLabels,
  PRIORITY_CHOICES,
  priorityKeyword,
  priorityLabel,
  STATUS_CHOICES,
} from "../lib/issues";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { AssigneeMark, IssueLamp, PriorityMark } from "./IssueMarks";
import { KeyHint } from "./KeyHint";
import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { PlainButton, TextInput } from "../lib/astryx";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";

export type PickerKind = "status" | "priority" | "assignee" | "labels";

export interface ChoiceOption<T> {
  value: T;
  label: string;
  hint?: string;
  mark?: ReactNode;
}

/**
 * A short modal list: number keys pick (1–9), arrows move, Enter picks the
 * focused row, Esc closes. The current value is marked and focused first.
 */
export function ChoiceDialog<T extends string | number>({
  open,
  title,
  description,
  options,
  current,
  onPick,
  onClose,
}: {
  open: boolean;
  title: string;
  description?: string;
  options: ChoiceOption<T>[];
  current?: T;
  onPick: (value: T) => void;
  onClose: () => void;
}): ReactNode {
  const listRef = useRef<HTMLElement | null>(null);

  const onKeyDown = (event: ReactKeyboardEvent<HTMLElement>) => {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    if (/^[1-9]$/.test(event.key)) {
      const option = options[Number(event.key) - 1];
      if (option) {
        event.preventDefault();
        onPick(option.value);
      }
      return;
    }
    if (!["ArrowDown", "ArrowUp", "j", "k", "Home", "End"].includes(event.key)) return;
    const items = Array.from(listRef.current?.querySelectorAll<HTMLButtonElement>("button") ?? []);
    if (!items.length) return;
    event.preventDefault();
    const index = items.indexOf(document.activeElement as HTMLButtonElement);
    const next =
      event.key === "Home"
        ? 0
        : event.key === "End"
          ? items.length - 1
          : event.key === "ArrowDown" || event.key === "j"
            ? (index + 1) % items.length
            : (index - 1 + items.length) % items.length;
    items[next]?.focus();
  };

  return (
    <Dialog open={open} onClose={onClose} title={title} description={description} width={420}>
      <VStack gap={0.5} ref={listRef} onKeyDown={onKeyDown}>
        {options.map((option, index) => {
          const isCurrent = option.value === current;
          return (
            <PlainButton
              key={String(option.value)}
              className="choice"
              data-current={isCurrent}
              aria-current={isCurrent ? "true" : undefined}
              data-autofocus={isCurrent || (current === undefined && index === 0) ? true : undefined}
              onClick={() => onPick(option.value)}
            >
              {index < 9 ? <KeyHint className="choice__key">{index + 1}</KeyHint> : <span className="choice__key" />}
              {option.mark ? <span className="choice__mark">{option.mark}</span> : null}
              <span className="choice__text">
                <span className="choice__label">{option.label}</span>
                {option.hint ? <span className="choice__hint">{option.hint}</span> : null}
              </span>
              {isCurrent ? <Icon name="check" size={14} className="choice__check" /> : null}
            </PlainButton>
          );
        })}
      </VStack>
    </Dialog>
  );
}

/** Labels: toggle the ones in use, or type new ones (comma separates). */
export function LabelsDialog({
  open,
  title,
  labels,
  onSave,
  onClose,
}: {
  open: boolean;
  title: string;
  labels: string[];
  onSave: (labels: string[]) => void;
  onClose: () => void;
}): ReactNode {
  const [selected, setSelected] = useState<string[]>(labels);
  const [draft, setDraft] = useState("");
  const formId = useId();
  const labelsApi = useApi((signal) => listIssueLabels(signal), [open], { enabled: open });

  useEffect(() => {
    if (open) {
      setSelected(labels);
      setDraft("");
    }
    // Reset only when the dialog opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const known = useMemo(() => {
    const names = (labelsApi.data?.labels ?? []).map((label) => label.name);
    for (const label of selected) {
      if (!names.some((name) => name.toLowerCase() === label.toLowerCase())) names.push(label);
    }
    const needle = draft.trim().toLowerCase();
    return needle ? names.filter((name) => name.toLowerCase().includes(needle)) : names;
  }, [labelsApi.data, selected, draft]);

  const labelCount = (name: string) => {
    const count = labelsApi.data?.labels.find((label) => label.name.toLowerCase() === name.toLowerCase())?.count;
    return count === undefined ? "" : formatNumber(count);
  };
  const has = (name: string) => selected.some((label) => label.toLowerCase() === name.toLowerCase());
  const toggle = (name: string) =>
    setSelected((current) =>
      has(name) ? current.filter((label) => label.toLowerCase() !== name.toLowerCase()) : parseLabels(name, current),
    );

  const save = () => {
    onSave(parseLabels(draft, selected));
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      description={t("issuePickers.labels.description")}
      width={440}
      footerNote={selected.length ? t("issuePickers.labels.selected", { count: selected.length }) : t("issuePickers.labels.none")}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" onClick={onClose} />
          <Button label={t("issuePickers.labels.save")} variant="primary" type="submit" form={formId} />
        </>
      }
    >
      <form
        id={formId}
        onSubmit={(event) => {
          event.preventDefault();
          save();
        }}
      >
        <VStack gap={4}>
          <TextInput
            label={t("issuePickers.labels.add.label")}
            description={t("issuePickers.labels.add.description")}
            hasAutoFocus
            value={draft}
            placeholder={t("issuePickers.labels.add.placeholder")}
            maxLength={200}
            onChange={(value) => setDraft(value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                event.preventDefault();
                save();
                return;
              }
              if (event.key === "Enter" && draft.trim()) {
                event.preventDefault();
                setSelected((current) => parseLabels(draft, current));
                setDraft("");
              }
            }}
          />
          {known.length ? (
            // Standalone items: a label matches whatever its case, which a value list cannot.
            <CheckboxList label={t("issuePickers.labels.list")} isLabelHidden hasDividers controlClassName="labels-editor__list">
              {known.map((name) => (
                <CheckboxListItem
                  key={name}
                  value={name}
                  label={<span className="issue-label">{name}</span>}
                  aria-label={name}
                  isChecked={has(name)}
                  onCheck={() => toggle(name)}
                  endContent={
                    <span className="labels-editor__count tabular">
                      {labelCount(name)}
                    </span>
                  }
                />
              ))}
            </CheckboxList>
          ) : (
            <p className="form-hint form-hint--empty">
              {labelsApi.loading ? t("issuePickers.labels.loading") : t("issuePickers.labels.empty")}
            </p>
          )}
        </VStack>
      </form>
    </Dialog>
  );
}

export function statusOptions(): ChoiceOption<IssueStatus>[] {
  return STATUS_CHOICES.map((status) => ({
    value: status,
    label: issueStatusLabel(status),
    hint:
      status === "done"
        ? t("issuePickers.status.doneHint")
        : status === "cancelled"
          ? t("issuePickers.status.cancelledHint")
          : status === "triage"
            ? t("issuePickers.status.triageHint")
            : status === "deferred"
              ? t("issuePickers.status.deferredHint")
              : undefined,
    mark: <IssueLamp status={status} />,
  }));
}

export function priorityOptions(): ChoiceOption<IssuePriority>[] {
  return PRIORITY_CHOICES.map((priority) => ({
    value: priority,
    label: priorityLabel(priority),
    mark: <PriorityMark priority={priority} />,
  }));
}

/**
 * The status, priority, assignee and labels pickers for one issue. Opening
 * one is `setPicker({kind, issue})`; a pick saves straight away.
 */
export function IssuePickers({
  picker,
  onClose,
  onUpdated,
}: {
  picker: { kind: PickerKind; issue: Issue } | null;
  onClose: () => void;
  onUpdated: (issue: IssueDetail) => void;
}): ReactNode {
  const save = async (input: UpdateIssueInput, success: (identifier: string) => string) => {
    if (!picker) return;
    const issue = picker.issue;
    onClose();
    try {
      const updated = await updateIssue(issue.id, input);
      onUpdated(updated);
      toast.success(success(issue.identifier));
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };

  const issue = picker?.issue;
  const name = issue ? `${issue.identifier}` : "";

  // Signed in, "You" is the reader's own account, which is how the server
  // stores "me"; the other people follow.
  const viewerId = useViewer().user?.id;
  const people = usePeople();
  const assigneeOptions = useMemo<ChoiceOption<string>[]>(() => {
    const me = viewerId ?? "me";
    return [
      { value: "", label: t("issuePickers.assignee.unassigned"), mark: <AssigneeMark assignee="" /> },
      {
        value: me,
        label: t("issuePickers.assignee.you"),
        hint: viewerId ? t("issuePickers.assignee.youAccountHint") : t("issuePickers.assignee.youHint"),
        mark: <AssigneeMark assignee={me} />,
      },
      ...people
        .filter((person) => person.id !== viewerId)
        .map((person) => {
          const ref = { id: person.id, name: userName(person) };
          return {
            value: person.id,
            label: ref.name,
            hint: t("issuePickers.assignee.personHint"),
            mark: <AssigneeMark assignee={person.id} person={ref} />,
          };
        }),
    ];
  }, [people, viewerId]);

  return (
    <>
      {picker?.kind === "status" ? (
        <ChoiceDialog
          open
          title={t("issuePickers.status.title", { identifier: name })}
          options={statusOptions()}
          current={issue?.status}
          onPick={(status) =>
            status === issue?.status
              ? onClose()
              : void save({ status }, (identifier) =>
                  t("issuePickers.toast.status", { identifier, status: issueStatusLabel(status) }),
                )
          }
          onClose={onClose}
        />
      ) : null}
      {picker?.kind === "priority" ? (
        <ChoiceDialog
          open
          title={t("issuePickers.priority.title", { identifier: name })}
          description={t("issuePickers.priority.description")}
          options={priorityOptions()}
          current={issue?.priority}
          onPick={(priority) =>
            priority === issue?.priority
              ? onClose()
              : void save({ priority }, (identifier) =>
                  t("issuePickers.toast.priority", { identifier, level: priorityKeyword(priority) }),
                )
          }
          onClose={onClose}
        />
      ) : null}
      {picker?.kind === "assignee" ? (
        <ChoiceDialog
          open
          title={t("issuePickers.assignee.title", { identifier: name })}
          description={t("issuePickers.assignee.description")}
          options={assigneeOptions}
          current={issue?.assignee}
          onPick={(assignee) =>
            assignee === issue?.assignee
              ? onClose()
              : void save(
                  { assignee },
                  (identifier) =>
                    assignee === ""
                      ? t("issuePickers.toast.unassigned", { identifier })
                      : t("issuePickers.toast.assigned", {
                          identifier,
                          name:
                            assigneeOptions.find((option) => option.value === assignee)?.label ??
                            t("issues.assignee.person"),
                        }),
                )
          }
          onClose={onClose}
        />
      ) : null}
      {picker?.kind === "labels" ? (
        <LabelsDialog
          open
          title={t("issuePickers.labels.title", { identifier: name })}
          labels={issue?.labels ?? []}
          onSave={(labels) => void save({ labels }, (identifier) => t("issuePickers.toast.labels", { identifier }))}
          onClose={onClose}
        />
      ) : null}
    </>
  );
}
