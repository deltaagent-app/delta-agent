import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { ErrorText } from "../../components/ErrorText";
import { t } from "../../i18n";
import { planCircle, putItem } from "../../lib/agentPlans";
import type { IssuePriority, PlanItem, PlanItemEdit, PlanIssueEdit, PlanProject, TaskDifficulty } from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { formatList } from "../../lib/format";
import { parseLabels, PRIORITY_CHOICES, priorityLabel } from "../../lib/issues";

/*
 * The forms in the outline of a plan (PlanOutline.tsx): one item, the issue
 * above them, and the project that is made with them. Each saves as one edit
 * of the plan, and keeps what was typed until that got through.
 */

/** The server's limits (issueDraft, maxChoiceReason). */
const MAX_TITLE = 200;
const MAX_REASON = 300;
const DIFFICULTIES: readonly TaskDifficulty[] = ["small", "normal", "hard", "very_hard"];

export const difficultyLabel = (difficulty: string) => t("agentPlan.difficulty", { difficulty });

/** Which items wait for each other, in plain words; "" for a plan without a circle. */
export function circleText(items: readonly Pick<PlanItem, "id" | "title" | "blocked_by">[]): string {
  const circle = planCircle(items);
  if (!circle) return "";
  const name = (id: string) => items.find((item) => item.id === id)?.title || t("agentPlan.item.new");
  const steps = circle.map((id, index) => t("agentPlan.circle.step", { item: name(id), other: name(circle[(index + 1) % circle.length]!) }));
  return t("agentPlan.circle", { steps: formatList(steps) });
}

interface FormProps<T> {
  value: T;
  /** The plan changed since this was opened, so saving puts it into another version. */
  changed: boolean;
  /** Why the last try to save was refused. */
  error: unknown;
  busy: boolean;
  onSave: (value: T) => void;
  onCancel: () => void;
}

/** What the forms share: focus on the first field, what went wrong, and the two buttons. */
function PlanForm({ legend, changed, error, busy, onSubmit, onCancel, children }: {
  legend: string;
  changed: boolean;
  error: unknown;
  busy: boolean;
  onSubmit: () => void;
  onCancel: () => void;
  children: ReactNode;
}): ReactNode {
  const form = useRef<HTMLFormElement>(null);
  const titleId = useId();
  useEffect(() => form.current?.querySelector<HTMLElement>("input, textarea")?.focus(), []);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!busy) onSubmit();
  };
  return (
    <form ref={form} className="agent-preview__item" aria-labelledby={titleId} onSubmit={submit}>
      <h4 className="agent-preview__legend" id={titleId}>{legend}</h4>
      {children}
      {changed ? <p className="agent-action__error" role="alert">{t("agentPlan.changed")}</p> : null}
      {error ? <p className="agent-action__error" role="alert"><ErrorText error={error} /></p> : null}
      <div className="agent-file__buttons">
        <Button label={t("common.save")} type="submit" size="sm" variant="primary" isLoading={busy} />
        <Button label={t("common.cancel")} size="sm" variant="secondary" onClick={() => { if (!busy) onCancel(); }} />
      </div>
    </form>
  );
}

/** The fields every issue has. problem is what is wrong with its title. */
function IssueFields({ value, problem, hint, onChange, children }: {
  value: PlanIssueEdit;
  problem: boolean;
  hint: string;
  onChange: (patch: Partial<PlanIssueEdit>) => void;
  /** Stands beside the priority. */
  children?: ReactNode;
}): ReactNode {
  const [labels, setLabels] = useState(() => (value.labels ?? []).join(", "));
  return (
    <>
      <TextInput
        label={t("common.field.title")}
        isRequired
        value={value.title}
        maxLength={MAX_TITLE}
        status={problem ? { type: "error", message: t("agentPlan.titleMissing") } : undefined}
        onChange={(title) => onChange({ title: title.replace(/\n/g, " ") })}
      />
      <TextArea
        label={t("common.field.description")}
        description={hint}
        isOptional
        rows={5}
        value={value.description ?? ""}
        onChange={(description) => onChange({ description })}
      />
      <div className="agent-plan__fields">
        <Selector
          label={t("agentPlan.priority")}
          size="sm"
          value={String(value.priority)}
          onChange={(priority) => onChange({ priority: Number(priority) as IssuePriority })}
          options={PRIORITY_CHOICES.map((priority) => ({ value: String(priority), label: priorityLabel(priority) }))}
        />
        {children}
        <TextInput
          label={t("agentFile.labels")}
          description={t("agentFile.labels.hint")}
          isOptional
          value={labels}
          onChange={(text) => {
            setLabels(text);
            onChange({ labels: parseLabels(text) });
          }}
        />
      </div>
    </>
  );
}

/** The issue the items belong to. */
export function ParentEditor({ value: given, onSave, ...form }: FormProps<PlanIssueEdit>): ReactNode {
  const [value, setValue] = useState(given);
  const [tried, setTried] = useState(false);
  const missing = !value.title.trim();
  return (
    <PlanForm {...form} legend={t("agentPlan.parent.edit")} onSubmit={() => { setTried(true); if (!missing) onSave(value); }}>
      <IssueFields value={value} problem={tried && missing} hint={t("agentPlan.parent.descriptionHint")} onChange={(patch) => setValue((held) => ({ ...held, ...patch }))} />
    </PlanForm>
  );
}

/** One item, with how hard it is and what it waits for. */
export function ItemEditor({ value: given, items, isNew, onSave, ...form }: FormProps<PlanItemEdit> & {
  /** Every item as the plan has it now. */
  items: readonly PlanItemEdit[];
  isNew: boolean;
}): ReactNode {
  const [value, setValue] = useState(given);
  const [tried, setTried] = useState(false);
  const [circle, setCircle] = useState("");
  const missing = !value.title.trim();
  const set = (patch: Partial<PlanItemEdit>) => setValue((held) => ({ ...held, ...patch }));
  // One that left the plan meanwhile is not waited for.
  const others = items.filter(({ id }) => id !== value.id);
  const blockers = others.map(({ id }) => id).filter((id) => value.blocked_by?.includes(id));
  /** Has the item wait for another, unless that one waits for it: then it says so. */
  const wait = (id: string, on: boolean) => {
    const blocked_by = on ? [...blockers, id] : blockers.filter((other) => other !== id);
    const problem = on ? circleText(putItem(items, { ...value, blocked_by })) : "";
    setCircle(problem);
    if (!problem) set({ blocked_by });
  };
  return (
    <PlanForm
      {...form}
      legend={isNew ? t("agentPlan.item.new") : t("agentPlan.item.edit", { title: given.title })}
      onSubmit={() => { setTried(true); if (!missing) onSave({ ...value, blocked_by: blockers }); }}
    >
      <IssueFields value={value} problem={tried && missing} hint={t("agentPlan.item.descriptionHint")} onChange={set}>
        <Selector
          label={t("agentAction.startTask.difficulty")}
          size="sm"
          value={value.difficulty}
          onChange={(difficulty) => set({ difficulty: difficulty as TaskDifficulty })}
          options={DIFFICULTIES.map((difficulty) => ({ value: difficulty, label: difficultyLabel(difficulty) }))}
        />
      </IssueFields>
      <TextInput
        label={t("agentPlan.item.reason")}
        description={t("agentPlan.item.reasonHint")}
        isOptional
        value={value.reason ?? ""}
        maxLength={MAX_REASON}
        onChange={(reason) => set({ reason })}
      />
      {others.length ? (
        <fieldset className="agent-file__choices">
          <legend className="agent-file__legend">{t("agentPlan.item.blockers")}</legend>
          <div className="agent-plan__blockers">
            {others.map((other) => (
              <CheckboxInput
                key={other.id}
                size="sm"
                label={t("agentPlan.item.numbered", { number: items.indexOf(other) + 1, title: other.title })}
                value={blockers.includes(other.id)}
                onChange={(on) => wait(other.id, on)}
              />
            ))}
          </div>
          {circle ? <p className="agent-action__error" role="alert">{circle}</p> : null}
        </fieldset>
      ) : null}
    </PlanForm>
  );
}

/** The project that is made with the plan. Where it comes from stays. */
export function ProjectEditor({ value: given, onSave, ...form }: FormProps<PlanProject>): ReactNode {
  const [value, setValue] = useState(given);
  const set = (patch: Partial<PlanProject>) => setValue((held) => ({ ...held, ...patch }));
  const save = () => {
    // The sign-in was chosen for the address: for another one it is chosen again.
    const { connection, ...rest } = value;
    onSave(value.url === given.url && connection !== undefined ? { ...rest, connection } : rest);
  };
  return (
    <PlanForm {...form} legend={t("agentPlan.project.edit")} onSubmit={save}>
      <TextInput label={t("common.field.name")} isRequired value={value.name} onChange={(name) => set({ name })} />
      <TextInput label={t("common.field.description")} isOptional value={value.description ?? ""} onChange={(description) => set({ description })} />
      <TextInput
        label={t("agentAction.createProject.location")}
        description={t("agentPlan.project.folderHint", { start: value.start === "existing_folder" ? "there" : "new" })}
        isRequired
        value={value.folder}
        onChange={(folder) => set({ folder })}
      />
      {value.start === "clone" ? (
        <>
          <TextInput label={t("agentAction.createProject.address")} isRequired value={value.url ?? ""} onChange={(url) => set({ url })} />
          <TextInput label={t("agentAction.createProject.branch")} isOptional value={value.branch ?? ""} onChange={(branch) => set({ branch })} />
        </>
      ) : null}
    </PlanForm>
  );
}
