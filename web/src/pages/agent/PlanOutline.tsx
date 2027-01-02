import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { IconButton } from "@astryxdesign/core/IconButton";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon, type IconName } from "../../components/Icon";
import { PriorityMark } from "../../components/IssueMarks";
import { Markdown } from "../../components/Markdown";
import { focusRunsIn, RunsInField } from "../../components/RunsInField";
import { t } from "../../i18n";
import { MAX_PLAN_ITEMS, moveItem, newItemId, planEdit, putItem, removeItem, waitingFor } from "../../lib/agentPlans";
import {
  ApiError,
  approveThreadPlan,
  cancelCloneJob,
  discardThreadPlan,
  editThreadPlan,
  errorMessage,
  type AgentMessage,
  type AgentPlan,
  type PlanEdit,
  type PlanItem,
  type PlanIssue,
  type SandboxState,
} from "../../lib/api";
import { formatList } from "../../lib/format";
import { trackerName } from "../../lib/issueTracker";
import { difficultyLabel, ItemEditor, ParentEditor, ProjectEditor } from "./PlanEditors";
import { CreatedPlan, useTakesFocus } from "./PlanProgress";
import { AskedProject, RunningClone } from "./ProjectAction";

/*
 * A plan an agent drafted: an issue with ordered sub-issues, as an outline the
 * person edits, approves once and then follows. The server holds the plan and
 * checks every edit and the approval (internal/orchestrator/thread_plans.go);
 * nothing of a draft is in Work.
 *
 * Every edit is one request with the whole outline and the revision it was
 * made from. One of an old revision is refused: the outline then shows the
 * new one, and an open form keeps what was typed.
 */

interface PlanProps {
  threadId: string;
  plan: AgentPlan;
  writable: boolean;
  /** The thread is read-only: a draft can only be thrown away. */
  rejectOnly: boolean;
  /** The plan as an answer just gave it. */
  onPlan: (plan: AgentPlan) => void;
  /** Reads the thread again. */
  onChanged: () => void;
  /** It was discarded here, and has left the page. */
  onGone: () => void;
  /** It was approved here just now. */
  approved: boolean;
}

export function AgentPlans({ turns, ...rest }: Pick<PlanProps, "threadId" | "writable" | "rejectOnly" | "onChanged" | "onGone"> & {
  /** The turn's openers, the retried ones first. */
  turns: readonly AgentMessage[];
}): ReactNode {
  return turns.flatMap((turn) => turn.plans ?? []).map((plan) => <Plan key={plan.id} plan={plan} {...rest} />);
}

function Plan({ plan: read, onChanged, ...rest }: Omit<PlanProps, "onPlan" | "approved">): ReactNode {
  // The answer to an edit is newer than the thread, until that was read again.
  const [answer, setAnswer] = useState<{ plan: AgentPlan; over: AgentPlan } | null>(null);
  const plan = answer && (answer.over === read || answer.plan.revision > read.revision) ? answer.plan : read;
  const props: PlanProps = {
    ...rest, plan, onChanged, approved: Boolean(answer),
    onPlan: (next) => {
      setAnswer({ plan: next, over: read });
      onChanged();
    },
  };
  if (plan.project && !plan.project.name) return <HiddenPlan {...props} />;
  if (plan.state === "creating") return <CreatingPlan {...props} />;
  return plan.state === "created" ? <CreatedPlan {...props} /> : <DraftPlan {...props} />;
}

/** A plan for a project out of the person's reach: nothing of it. */
function HiddenPlan(props: PlanProps): ReactNode {
  const titleId = useId();
  return (
    <section className="agent-file agent-plan" aria-labelledby={titleId}>
      <h3 className="agent-file__title" id={titleId}>{t("agentPlan.title")}</h3>
      <p className="agent-file__hint">{t("agentPlan.hidden")}</p>
      {props.plan.state === "draft" && props.writable ? <div className="agent-file__buttons"><Discard {...props} /></div> : null}
    </section>
  );
}

/** Its new project is being made; the issues follow by themselves. */
function CreatingPlan({ plan, writable, rejectOnly, onChanged, approved }: PlanProps): ReactNode {
  const titleId = useId();
  const title = useTakesFocus(approved);
  const running = t("agentPlan.creating", { start: plan.new_project?.start === "clone" ? "clone" : "folder", project: plan.new_project?.name ?? "" });
  const job = plan.clone_job;
  return (
    <section className="agent-file agent-plan" aria-labelledby={titleId}>
      <h3 className="agent-file__title" id={titleId} tabIndex={-1} ref={title}>{t("agentPlan.named", { title: plan.parent.title })}</h3>
      {job ? (
        <RunningClone job={job} running={running} onStop={writable && !rejectOnly ? () => cancelCloneJob(job) : undefined} onChanged={onChanged} />
      ) : (
        <p className="agent-filed__item" role="status">
          <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" />
          <span className="agent-action__line">{running}</span>
        </p>
      )}
      <p className="agent-file__hint">{t("agentPlan.creating.next", { count: plan.items.length + 1 })}</p>
    </section>
  );
}

/** Which form is open: that of the parent, the project, or an item. */
type Editing = { what: "parent" } | { what: "project" } | { what: "item"; item: PlanItem; isNew: boolean };

function DraftPlan(props: PlanProps): ReactNode {
  const { threadId, plan, writable, rejectOnly, onPlan, onChanged } = props;
  const { parent, items, new_project: project } = plan;
  const titleId = useId();
  const section = useRef<HTMLElement>(null);
  /** The controls one of which takes the focus once the outline shows the change, the first that can. */
  const focus = useRef<string[]>([]);
  const [editing, setEditing] = useState<Editing | null>(null);
  /** The revision the open form was made from. */
  const [seen, setSeen] = useState(plan.revision);
  const [removing, setRemoving] = useState<PlanItem | null>(null);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  const [start, setStart] = useState(false);
  /** Sandbox or host for the project it creates: the person chooses, never the agent. */
  const [runsIn, setRunsIn] = useState<SandboxState | "">("");
  const [missing, setMissing] = useState(false);
  const runsInRef = useRef<HTMLDivElement>(null);
  const [busy, setBusy] = useState<"edit" | "approve" | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [said, setSaid] = useState("");
  const may = writable && !rejectOnly;
  const idle = may && !editing;

  useEffect(() => {
    if (!focus.current.length || busy) return;
    const wanted = focus.current;
    focus.current = [];
    for (const name of wanted) {
      const control = section.current?.querySelector<HTMLElement>(`[data-plan="${CSS.escape(name)}"]`);
      control?.focus();
      if (control && document.activeElement === control) return;
    }
  });

  /** Sends something that changes the plan. Whatever is refused leaves the outline as it is. */
  const send = async (what: "edit" | "approve", call: () => Promise<AgentPlan>): Promise<boolean> => {
    if (busy) return false;
    setBusy(what);
    setError(null);
    try {
      onPlan(await call());
      return true;
    } catch (failure) {
      // Changed or approved elsewhere: the thread has it as it is now.
      if (failure instanceof ApiError && failure.status === 409) onChanged();
      setError(failure);
      return false;
    } finally {
      setBusy(null);
    }
  };
  const edit = (change: Partial<Omit<PlanEdit, "revision">>) => send("edit", () => editThreadPlan(threadId, plan.id, planEdit(plan, change)));

  const openForm = (next: Editing) => {
    setSeen(plan.revision);
    setError(null);
    setEditing(next);
  };
  const closeForm = (...to: string[]) => {
    focus.current = to;
    setError(null);
    setEditing(null);
  };
  const save = async (change: Partial<Omit<PlanEdit, "revision">>, ...to: string[]) => {
    setSeen(plan.revision);
    if (await edit(change)) closeForm(...to);
  };
  const form = { changed: plan.revision !== seen, error, busy: busy === "edit" };

  const move = async (item: PlanItem, by: -1 | 1) => {
    const moved = moveItem(items, item.id, by);
    if (!await edit({ items: moved })) return;
    focus.current = by < 0 ? [`up ${item.id}`, `down ${item.id}`] : [`down ${item.id}`, `up ${item.id}`];
    setSaid(t("agentPlan.item.moved", { title: item.title, number: moved.findIndex(({ id }) => id === item.id) + 1, count: moved.length }));
  };
  const remove = async (item: PlanItem) => {
    if (!await edit({ items: removeItem(items, item.id) })) return;
    setRemoving(null);
    const at = items.indexOf(item);
    const near = items[at + 1] ?? items[at - 1];
    focus.current = [...(near ? [`edit ${near.id}`] : []), "title"];
    setSaid(t("agentPlan.item.removed", { title: item.title }));
  };
  const approve = () => {
    setMissing(Boolean(project) && !runsIn);
    if (project && !runsIn) {
      focusRunsIn(runsInRef);
      return;
    }
    void send("approve", () => approveThreadPlan(threadId, plan.id, {
      revision: plan.revision, ...(start ? { start } : {}), ...(plan.tracker ? { tracker: plan.tracker } : {}), ...(project && runsIn ? { runs_in: runsIn } : {}),
    }));
  };

  const editor = (item: PlanItem, isNew: boolean) => (
    <ItemEditor
      key={item.id} {...form} value={item} items={items} isNew={isNew}
      onSave={(value) => void save({ items: putItem<PlanEdit["items"][number]>(items, value) }, `edit ${item.id}`)}
      onCancel={() => closeForm(isNew ? "add" : `edit ${item.id}`)}
    />
  );
  // One that is new, or that somebody removed while it was open, stands last.
  const loose = editing?.what === "item" && !items.some(({ id }) => id === editing.item.id) ? editing : null;
  const texts = items.filter(({ description, reason }) => description || reason).map(({ id }) => id);
  const allOpen = texts.every((id) => open.has(id));
  const atOnce = plan.at_once ?? 0;
  const unlinked = project?.unlinked === true;

  return (
    <section className="agent-file agent-action agent-plan" data-waits="plan" ref={section} aria-labelledby={titleId} aria-busy={busy ? true : undefined}>
      <div className="agent-action__head">
        <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
        <h3 className="agent-file__title" id={titleId} tabIndex={-1} data-plan="title">{t("agentPlan.draft")}</h3>
        {plan.project ? (
          <span className="agent-action__project">
            <Icon name="folder" size={12} />
            <span>{plan.project.name}</span>
          </span>
        ) : null}
        {plan.edited ? <span className="agent-filed__state">{t("agentPlan.edited")}</span> : null}
      </div>
      <p className="sr-only" role="status">{said}</p>

      {project ? (
        editing?.what === "project" ? (
          <ProjectEditor {...form} value={project} onSave={(value) => void save({ new_project: value }, "edit project")} onCancel={() => closeForm("edit project")} />
        ) : (
          <div className="agent-plan__part">
            <div className="agent-plan__part-head">
              <h4 className="agent-filed__title">{t("agentPlan.project")}</h4>
              {idle ? <Tool name="edit project" icon="edit" label={t("agentPlan.project.edit")} onClick={() => openForm({ what: "project" })} /> : null}
            </div>
            <AskedProject title={project.name} input={{ ...project }} />
          </div>
        )
      ) : null}

      {editing?.what === "parent" ? (
        <ParentEditor {...form} value={parent} onSave={(value) => void save({ parent: value }, "edit parent")} onCancel={() => closeForm("edit parent")} />
      ) : (
        <div className="agent-plan__part">
          <div className="agent-plan__part-head">
            <p className="agent-file__shared-title">{parent.title}</p>
            {idle ? <Tool name="edit parent" icon="edit" label={t("agentPlan.parent.edit")} onClick={() => openForm({ what: "parent" })} /> : null}
          </div>
          <Facts issue={parent} />
          {parent.description ? <Markdown content={parent.description} className="agent-file__shared-text" /> : null}
        </div>
      )}

      <div className="agent-plan__part-head">
        <h4 className="agent-filed__title">{t("agentPlan.items", { count: items.length })}</h4>
        {texts.length && !editing ? (
          <Button
            label={allOpen ? t("agentPlan.hideTexts") : t("agentPlan.showTexts")}
            size="sm" variant="ghost" aria-expanded={allOpen}
            onClick={() => setOpen(new Set(allOpen ? [] : texts))}
          />
        ) : null}
      </div>
      <ol className="agent-plan__items">
        {items.map((item, index) => (
          <li key={item.id} className="agent-plan__item">
            {editing?.what === "item" && editing.item.id === item.id ? editor(editing.item, false) : (
              <>
                <div className="agent-plan__part-head">
                  <p className="agent-plan__name">
                    <span className="agent-plan__number">{index + 1}</span>
                    <span className="agent-file__shared-title">{item.title}</span>
                  </p>
                  {idle ? (
                    <span className="agent-preview__item-tools">
                      <Tool name={`edit ${item.id}`} icon="edit" label={t("agentPlan.item.edit", { title: item.title })} onClick={() => openForm({ what: "item", item, isNew: false })} />
                      <Tool name={`up ${item.id}`} icon="chevron-up" label={t("agentPlan.item.up", { title: item.title })} off={index === 0} onClick={() => void move(item, -1)} />
                      <Tool name={`down ${item.id}`} icon="chevron-down" label={t("agentPlan.item.down", { title: item.title })} off={index === items.length - 1} onClick={() => void move(item, 1)} />
                      {items.length > 1 ? (
                        <Tool name={`remove ${item.id}`} icon="trash" label={t("agentPlan.item.remove", { title: item.title })} onClick={() => { setError(null); setRemoving(item); }} />
                      ) : null}
                    </span>
                  ) : null}
                </div>
                <div className="agent-plan__more">
                  <Facts issue={item} difficulty={item.difficulty}>
                    {item.blocked_by?.length ? (
                      <span>{t("agentPlan.item.waitsFor", { items: formatList(item.blocked_by.map((id) => String(items.findIndex((other) => other.id === id) + 1))) })}</span>
                    ) : null}
                  </Facts>
                  {item.description || item.reason ? (
                    <details
                      className="agent-change__more agent-change__done"
                      open={open.has(item.id)}
                      onToggle={(event) => {
                        const on = event.currentTarget.open;
                        if (on === open.has(item.id)) return;
                        setOpen((held) => new Set(on ? [...held, item.id] : [...held].filter((id) => id !== item.id)));
                      }}
                    >
                      <summary>{t("common.field.description")}</summary>
                      {item.description ? <Markdown content={item.description} className="agent-file__shared-text" /> : null}
                      {item.reason ? <p className="agent-file__hint">{t("agentAction.startTask.difficulty.value", { difficulty: item.difficulty, reason: item.reason })}</p> : null}
                    </details>
                  ) : null}
                </div>
              </>
            )}
          </li>
        ))}
        {loose ? <li className="agent-plan__item">{editor(loose.item, true)}</li> : null}
      </ol>
      {idle ? (
        <div className="agent-file__buttons">
          <Button
            label={t("agentPlan.item.add")} size="sm" variant="secondary" data-plan="add"
            icon={<Icon name="plus" size={13} />} isDisabled={items.length >= MAX_PLAN_ITEMS}
            onClick={() => openForm({ what: "item", isNew: true, item: { id: newItemId(items), title: "", priority: 0, difficulty: "normal", blocked_by: items.slice(-1).map(({ id }) => id) } })}
          />
          {items.length >= MAX_PLAN_ITEMS ? <span className="agent-file__hint">{t("agentPlan.full", { max: MAX_PLAN_ITEMS })}</span> : null}
        </div>
      ) : null}

      {plan.untrusted ? <p className="agent-file__hint">{t("agentPlan.untrusted")}</p> : null}
      {plan.task_output ? <p className="agent-file__hint">{t("agentPlan.taskOutput")}</p> : null}
      {plan.tracker ? (
        <p className="agent-action__tracker">
          <Icon name="external" size={12} />
          <span>{t("agentPlan.tracker", { tracker: trackerName(plan.tracker) })}</span>
        </p>
      ) : null}
      {may && project ? (
        <RunsInField value={runsIn} onChange={setRunsIn} missing={missing} disabled={busy !== null} fieldRef={runsInRef} />
      ) : null}
      {may ? (
        <CheckboxInput
          size="sm"
          className="checkbox-row"
          label={t("agentPlan.start")}
          description={unlinked ? t("agentPlan.start.unlinked") : atOnce ? t("agentPlan.start.hint", { count: atOnce }) : t("agentPlan.start.none")}
          value={start && atOnce > 0 && !unlinked}
          isDisabled={!atOnce || unlinked}
          onChange={setStart}
        />
      ) : null}
      {may ? <p className="agent-file__hint">{project ? t("agentPlan.means.project") : t("agentPlan.means", { start: String(start) })}</p> : null}
      {plan.error && !error ? <p className="agent-action__error" role="alert">{t("agentAction.notDone")} {sentence(plan.error)} {t("agentPlan.again")}</p> : null}
      {error && !editing && !removing ? <p className="agent-action__error" role="alert">{t("agentAction.notDone")} <ErrorText error={error} /></p> : null}
      {writable ? (
        <div className="agent-file__buttons">
          {may ? (
            <Button
              label={project && !runsIn ? t("runsIn.submit") : t("agentPlan.approve", { project: !project ? "none" : project.start === "clone" ? "clone" : "folder", count: items.length + 1 })}
              size="sm" variant="primary" isDisabled={Boolean(editing) || busy === "edit"} isLoading={busy === "approve"} onClick={approve}
            />
          ) : null}
          <Discard {...props} />
          {editing ? <span className="agent-file__hint">{t("agentPlan.saveFirst")}</span> : null}
        </div>
      ) : null}
      {removing ? (
        <ConfirmDialog
          open
          title={t("agentPlan.remove.title", { title: removing.title })}
          description={removalText(items, removing)}
          confirmLabel={t("agentPlan.remove.confirm")}
          tone="danger"
          busy={busy === "edit"}
          error={error ? errorMessage(error) : null}
          onConfirm={() => void remove(removing)}
          onClose={() => { if (!busy) { setRemoving(null); setError(null); } }}
        />
      ) : null}
    </section>
  );
}

/** The server's reasons start in lower case; here they follow a full stop. */
const sentence = (reason: string) => `${reason.charAt(0).toUpperCase()}${reason.slice(1)}${/[.!?]$/.test(reason) ? "" : "."}`;

/** What happens to the items that waited for one that is removed. */
function removalText(items: readonly PlanItem[], gone: PlanItem): string {
  const quoted = (list: readonly PlanItem[]) => formatList(list.map(({ title }) => t("agentPlan.quoted", { title })));
  const waiting = waitingFor(items, gone.id);
  if (!waiting.length) return t("agentPlan.remove.free");
  const before = items.filter(({ id }) => gone.blocked_by?.includes(id));
  return before.length
    ? t("agentPlan.remove.passes", { waiting: quoted(waiting), count: waiting.length, before: quoted(before) })
    : t("agentPlan.remove.frees", { waiting: quoted(waiting), count: waiting.length });
}

function Tool({ name, icon, label, off = false, onClick }: { name: string; icon: IconName; label: string; off?: boolean; onClick: () => void }): ReactNode {
  return <IconButton label={label} tooltip={label} size="sm" variant="ghost" data-plan={name} icon={<Icon name={icon} size={13} />} isDisabled={off} onClick={onClick} />;
}

function Facts({ issue, difficulty, children }: { issue: PlanIssue; difficulty?: string; children?: ReactNode }): ReactNode {
  if (!issue.priority && !issue.labels?.length && !difficulty) return null;
  return (
    <div className="agent-action__facts">
      {issue.priority ? <PriorityMark priority={issue.priority} withLabel /> : null}
      {difficulty ? <span>{t("agentPlan.item.difficulty", { difficulty: difficultyLabel(difficulty) })}</span> : null}
      {issue.labels?.map((label) => <span key={label} className="tag-chip">{label}</span>)}
      {children}
    </div>
  );
}

function Discard({ threadId, plan, onChanged, onGone }: PlanProps): ReactNode {
  const gone = useRef(false);
  useEffect(() => () => {
    if (gone.current) onGone();
  }, [onGone]);
  const [asked, setAsked] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const discard = async () => {
    setBusy(true);
    setError(null);
    try {
      await discardThreadPlan(threadId, plan.id);
    } catch (failure) {
      // Gone already, or approved elsewhere: the thread shows which.
      const settled = failure instanceof ApiError && (failure.status === 404 || failure.status === 409);
      if (!settled) {
        setError(errorMessage(failure));
        setBusy(false);
        return;
      }
    }
    gone.current = true;
    setAsked(false);
    setBusy(false);
    onChanged();
  };
  return (
    <>
      <Button label={t("agentPlan.discard")} size="sm" variant="secondary" onClick={() => setAsked(true)} />
      <ConfirmDialog
        open={asked}
        title={t("agentPlan.discard.title")}
        description={t("agentPlan.discard.text")}
        confirmLabel={t("agentPlan.discard")}
        tone="danger"
        busy={busy}
        error={error}
        onConfirm={() => void discard()}
        onClose={() => { if (!busy) setAsked(false); }}
      />
    </>
  );
}
