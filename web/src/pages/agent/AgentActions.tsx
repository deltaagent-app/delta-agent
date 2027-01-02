import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { IssueLamp } from "../../components/IssueMarks";
import { focusRunsIn, RunsInField } from "../../components/RunsInField";
import { t } from "../../i18n";
import { ApiError, decideAgentAction, undoAgentAction, type AgentAction, type AgentMessage, type SandboxState } from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { deleteConfirm, deleteItems, isDeleteAction } from "../../lib/deleteActions";
import { formatDateTime } from "../../lib/format";
import { issueStatusLabel } from "../../lib/issues";
import { trackerName } from "../../lib/issueTracker";
import { AskedAutomation, automationActionHidden, automationActionWords, automationFilesIssue, HiddenAutomation, isAutomationAction, MadeAutomation, ranAutomation } from "./AutomationAction";
import { AskedBakeOff, bakeOffActionHidden, bakeOffActionWords, isBakeOffAction, MadeBakeOff } from "./BakeOffAction";
import { AskedCheck, checkActionHidden, checkActionWords, HiddenCheck, isCheckAction, SavedCheck } from "./CheckAction";
import { AskedControl, controlActionWords, isControlAction, MadeControl } from "./ControlAction";
import { AskedCredential, credentialActionWords, isCredentialAction, MadeCredential, TypedValues } from "./CredentialActions";
import { AskedCheckout, checkoutActionHidden, checkoutActionWords, isCheckoutAction, MadeCheckout } from "./CheckoutAction";
import { AskedDelete, deleteActionWords, MadeDelete } from "./DeleteAction";
import { IssueChange, issueChangeDone, issueChangeHasMore, IssueChangeMore, issueChangeWords, type ActionWords } from "./IssueChange";
import { Judgement } from "./Judgement";
import { AskedLibrary, HiddenLibrary, isLibraryAction, LibraryDone, libraryActionWords } from "./LibraryAction";
import { AskedNote, isNoteAction, noteActionWords, SavedNote } from "./NoteAction";
import { AskedProject, MadeProject, projectActionWords, RunningClone } from "./ProjectAction";
import { accessActionWords, AskedAccess, isAccessAction, MadeAccess } from "./AccessActions";
import { AskedTaskDecision, isTaskDecision, MadeTaskDecision, taskDecisionWords } from "./TaskDecisionAction";
import { AskedProtected, isProtectedAction, MadeProtected, protectedActionWords } from "./ProtectedBranchesAction";
import { useActionIssue, WorkIssueLink } from "./ProposalDrafts";
import type { ChosenOptions } from "./StartOptions";
import { AskedSettings, isSettingsAction, MadeSettings, settingsActionWords } from "./SettingsAction";
import { AskedTask, MadeTask, taskActionWords } from "./TaskAction";
import { HiddenTask } from "./TaskCard";

/*
 * What a turn's agent did in Work, and what it wants to do and waits for.
 * The server decides which changes need the person and checks everything
 * again when they accept one (internal/orchestrator/thread_actions.go).
 *
 * A new action works without a change here: its card then lists its input.
 * Give it words of its own in `words` and, if its input deserves better, a
 * case in `Asked`. Changes to issues have both in IssueChange.tsx, a new
 * project in ProjectAction.tsx, settings and spend limits in SettingsAction.tsx,
 * what happens with tasks in TaskAction.tsx, checks and rubrics in
 * CheckAction.tsx, a project's main checkout in CheckoutAction.tsx, schedules
 * and triggers in AutomationAction.tsx, bake-offs in BakeOffAction.tsx, a note
 * in NoteAction.tsx, protected branches in ProtectedBranchesAction.tsx,
 * secrets and connections in CredentialActions.tsx, deleting in DeleteAction.tsx,
 * what agents may do without asking in AccessActions.tsx.
 *
 * A sensitive action (`action.sensitive`) needs a signed-in person at every
 * level. Its card says so by itself, and asks for the text in `action.confirm`
 * when there is one; the server compares it. The values in `action.typed` are
 * secrets: the person types them, they go with the answer and the card forgets
 * them at once.
 */

export function actionWords(action: AgentAction): ActionWords {
  const { name, title } = action;
  return issueChangeWords(action) ?? projectActionWords(action) ?? taskActionWords(action) ?? noteActionWords(action) ?? checkActionWords(action) ?? libraryActionWords(action) ?? controlActionWords(action) ?? settingsActionWords(action) ?? checkoutActionWords(action) ?? automationActionWords(action) ?? bakeOffActionWords(action) ?? protectedActionWords(action) ?? taskDecisionWords(action) ?? credentialActionWords(action) ?? deleteActionWords(action) ?? accessActionWords(action) ?? {
    ask: t("agentAction.other.ask", { action: name }),
    accept: t("agentAction.other.accept"),
    running: t("agentAction.other.running", { action: name, title }),
    failed: t("agentAction.other.failed", { action: name, title }),
    rejected: t("agentAction.other.rejected", { action: name, title }),
  };
}

/** Everything the action asks for: accepting covers exactly this. */
function Asked({ action, chosen, onChoose, leftOut, onLeave }: {
  action: AgentAction;
  /** The items the person takes off a list, by id. */
  leftOut?: readonly string[];
  onLeave?: (ids: string[]) => void;
  chosen?: ChosenOptions;
  onChoose?: (chosen: ChosenOptions | undefined) => void;
}): ReactNode {
  const { input } = action;
  if (issueChangeWords(action)) {
    return <div className="agent-file__shared-body"><IssueChange action={action} /></div>;
  }
  if (projectActionWords(action)) return <AskedProject title={action.title} input={input} />;
  if (taskActionWords(action)) return <AskedTask action={action} chosen={chosen} onChoose={onChoose} />;
  if (isNoteAction(action)) return <AskedNote action={action} />;
  if (isCheckAction(action)) return <AskedCheck action={action} />;
  if (isLibraryAction(action)) return <AskedLibrary action={action} />;
  if (isControlAction(action)) return <AskedControl action={action} />;
  if (isSettingsAction(action)) return <AskedSettings input={input} />;
  if (isCheckoutAction(action)) return <AskedCheckout action={action} />;
  if (isBakeOffAction(action)) return <AskedBakeOff action={action} />;
  if (isAutomationAction(action)) return <AskedAutomation action={action} />;
  if (isProtectedAction(action)) return <AskedProtected input={input} />;
  if (isTaskDecision(action)) return <AskedTaskDecision action={action} />;
  if (isCredentialAction(action)) return <AskedCredential action={action} />;
  if (isDeleteAction(action)) return <AskedDelete action={action} leftOut={leftOut} onLeave={onLeave} />;
  if (isAccessAction(action)) return <AskedAccess action={action} />;
  return (
    <div className="agent-file__shared-body">
      <p className="agent-file__shared-title">{action.title}</p>
      <dl className="agent-action__input">
        {Object.entries(input).map(([key, value]) => (
          <div key={key}>
            <dt>{key}</dt>
            <dd>{typeof value === "string" ? value : JSON.stringify(value)}</dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

function reason(action: AgentAction): string {
  switch (action.approval) {
    case "library":
      return t("agentAction.reason.library");
    case "automation":
      return ranAutomation(action) ? t("agentAction.reason.automationRun") : t("agentAction.reason.automation");
    case "ask_first":
      return isNoteAction(action) ? t("agentAction.saveNote.askFirst") : t("agentAction.reason.askFirst");
    case "task_output":
      return t("agentAction.reason.taskOutput");
    case "work_text":
      return t("agentAction.reason.workText");
    case "own_words":
      return t("agentAction.reason.ownWords");
    case "closing":
      return action.name === "close_issue" ? t("agentAction.reason.closingIssue") : t("agentAction.reason.closing");
    case "cancelling":
      return t("agentAction.reason.cancelling");
    case "reopening":
      return t("agentAction.reason.reopening");
    case "pushing":
      return t("agentAction.reason.pushing");
    case "pulling":
      return t("agentAction.reason.pulling");
    case "switching":
      return t("agentAction.reason.switching");
    case "cleaning":
      return t("agentAction.reason.cleaning");
    case "check_command":
      return t("agentAction.reason.checkCommand");
    case "issue_work":
      return t("agentAction.reason.issueWork");
    case "stop_all":
      return t("agentAction.reason.stopAll");
    case "resuming":
      return t("agentAction.reason.resuming");
    case "push_failed":
      return t("agentAction.reason.pushFailed");
    case "untrusted":
      return t("agentAction.reason.untrusted");
    case "external":
      return t("agentAction.reason.external");
    case "sensitive":
      return t("agentAction.reason.sensitive");
    case "setting":
      return t("agentAction.reason.setting");
    case "new_project":
      return t("agentAction.reason.newProject");
    case "many_tasks":
      return t("agentAction.reason.manyTasks");
    case "tasks_today":
      return t("agentAction.reason.tasksToday");
    case "spent_today":
      return t("agentAction.reason.spentToday");
    case "kept_free":
      return t("agentAction.reason.keptFree");
    case "bake_off_choice":
      return t("agentAction.reason.bakeOffChoice");
    case "open_task":
      return t("agentAction.reason.openTask");
    default:
      return t("agentAction.reason.other");
  }
}

/** Why it waits: its reason, the limit it reached besides, and that it is a sensitive one. */
function Reasons({ action }: { action: AgentAction }): ReactNode {
  return (
    <>
      <p className="agent-file__hint">{reason(action)}</p>
      {action.limit && action.limit !== action.approval ? (
        <p className="agent-file__hint">{reason({ ...action, approval: action.limit })}</p>
      ) : null}
      {action.sensitive && action.approval !== "sensitive" ? <p className="agent-file__hint">{t("agentAction.reason.sensitive")}</p> : null}
    </>
  );
}

/** The server's reasons start in lower case; here they follow a full stop. */
const sentence = (reason = "") => reason.charAt(0).toUpperCase() + reason.slice(1);

function projectName(action: AgentAction): string {
  switch (action.project?.access) {
    case "ok":
    case "archived":
      return action.project.name ?? action.project.id;
    case "missing":
      return t("workSources.access.missing");
    default:
      return t("workSources.access.none");
  }
}

/** A change that waits: what it is, why it waits, and the two answers. */
function WaitingAction({ threadId, action, writable, rejectOnly, onDecided }: {
  threadId: string;
  action: AgentAction;
  writable: boolean;
  rejectOnly: boolean;
  onDecided: () => void;
}): ReactNode {
  const titleId = useId();
  const [busy, setBusy] = useState<"accept" | "reject" | null>(null);
  const [error, setError] = useState<unknown>(null);
  /** Accepted, but by now it waits for another reason: the one accepted before was not this one. */
  const [still, setStill] = useState<AgentAction | null>(null);
  /** The options of a start as the person changed them; the agent's until then. */
  const [chosen, setChosen] = useState<ChosenOptions>();
  /** What the person typed to confirm a sensitive change that asks for it. */
  const [typed, setTyped] = useState("");
  /** Sandbox or host for the project it creates: the person chooses, never the agent. */
  const [runsIn, setRunsIn] = useState<SandboxState | "">("");
  const [missing, setMissing] = useState(false);
  const runsInRef = useRef<HTMLDivElement>(null);
  /** The secret values they typed: only here, and gone once they are sent. */
  const [values, setValues] = useState<Record<string, string>>({});
  const [lines, setLines] = useState(false);
  /** The items the person takes off the list of what is deleted. */
  const [leftOut, setLeftOut] = useState<string[]>([]);
  const { ask, accept } = actionWords(action);
  // About a project or task out of the person's reach: there is nothing to agree to.
  const hiddenCheck = checkActionHidden(action) || checkoutActionHidden(action) || bakeOffActionHidden(action);
  const hiddenAutomation = automationActionHidden(action);
  const hiddenSensitive = Boolean(action.sensitive) && !action.title && !action.project?.name;
  const hidden = hiddenCheck || hiddenAutomation || hiddenSensitive || (Boolean(taskActionWords(action) || isControlAction(action) || isLibraryAction(action)) && !action.project?.name && !action.title);
  const only = rejectOnly || hidden;
  const creates = Boolean(projectActionWords(action));
  const confirm = deleteConfirm(action, leftOut);
  const nothingLeft = leftOut.length > 0 && deleteItems(action.input).every(({ id }) => leftOut.includes(id));
  const unconfirmed = nothingLeft || (Boolean(confirm) && typed.trim() !== confirm);
  const untyped = Boolean(action.typed?.some((name) => !values[name]));
  const decide = async (decision: "accept" | "reject") => {
    if (busy) return;
    if (decision === "accept" && creates) {
      setMissing(!runsIn);
      if (!runsIn) {
        focusRunsIn(runsInRef);
        return;
      }
    }
    setBusy(decision);
    setError(null);
    setStill(null);
    const secrets = action.typed?.length ? values : undefined;
    setValues({});
    try {
      const decided = await decideAgentAction(threadId, action.id, decision, decision === "accept" ? { options: chosen?.options, confirm: confirm ? typed.trim() : undefined, typed: secrets, leaveOut: leftOut.length ? leftOut : undefined, runsIn: (creates && runsIn) || undefined } : {});
      onDecided();
      if (decided.state !== "waiting") return;
      setStill(decided);
      setBusy(null);
    } catch (failure) {
      // Decided in another tab: the thread shows what it became.
      if (failure instanceof ApiError && failure.status === 409) onDecided();
      setError(failure);
      setBusy(null);
    }
  };
  return (
    <section className="agent-file agent-action" data-waits="approval" aria-labelledby={titleId}>
      <div className="agent-action__head">
        <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
        <h3 className="agent-file__title" id={titleId}>{ask}</h3>
        {projectActionWords(action) || ((isNoteAction(action) || isSettingsAction(action) || action.sensitive) && !action.project) ? null : (
          <span className="agent-action__project">
            <Icon name="folder" size={12} />
            <span>{projectName(action)}</span>
          </span>
        )}
      </div>
      {!hidden ? (
        <Asked
          action={action}
          chosen={chosen}
          onChoose={writable && !only && busy === null ? setChosen : undefined}
          leftOut={leftOut}
          onLeave={writable && !only && busy === null ? setLeftOut : undefined}
        />
      ) : hiddenCheck || hiddenSensitive ? <HiddenCheck /> : hiddenAutomation ? <HiddenAutomation /> : isLibraryAction(action) ? <HiddenLibrary /> : <HiddenTask />}
      {action.tracker && !only ? (
        <p className="agent-action__tracker">
          <Icon name="external" size={12} />
          <span>{t("agentAction.tracker", { tracker: trackerName(action.tracker) })}</span>
        </p>
      ) : null}
      {only || still ? null : <Reasons action={action} />}
      {/* What a push would send, a setting or an automation is, or what happens to the checkout has changed: the server's own reason says so. */}
      {still && !((still.name === "push_task" || isSettingsAction(still) || isCheckoutAction(still) || isAutomationAction(still)) && action.error) ? <p className="agent-action__error" role="alert">{t("agentAction.notDone")} {reason(still)}</p> : null}
      {error || action.error ? (
        <p className="agent-action__error" role="alert">
          {t("agentAction.notDone")} {error ? <ErrorText error={error} /> : sentence(action.error)}
        </p>
      ) : null}
      {confirm && writable && !only && !nothingLeft ? (
        <TextInput
          label={t("agentAction.confirm.label", { text: confirm })}
          value={typed}
          onChange={setTyped}
          isDisabled={busy !== null}
          autoComplete="off"
          hasSpellCheck={false}
        />
      ) : null}
      {writable && !only ? <TypedValues action={action} values={values} onChange={setValues} lines={lines} onLines={setLines} disabled={busy !== null} /> : null}
      {creates && writable && !only ? (
        <RunsInField value={runsIn} onChange={setRunsIn} missing={missing} disabled={busy !== null} fieldRef={runsInRef} />
      ) : null}
      {writable ? (
        <div className="agent-file__buttons">
          {only ? null : (
            <Button label={creates && !runsIn ? t("runsIn.submit") : accept} size="sm" variant="primary" isDisabled={busy !== null || unconfirmed || untyped} isLoading={busy === "accept"} onClick={() => void decide("accept")} />
          )}
          <Button label={t("agentAction.reject")} size="sm" variant="secondary" isDisabled={busy !== null} isLoading={busy === "reject"} onClick={() => void decide("reject")} />
        </div>
      ) : null}
    </section>
  );
}

/** Puts back what a finished action changed, or says that this happened. Nothing for one that cannot be put back. */
function UndoAction({ threadId, action, writable, onChanged }: {
  threadId: string;
  action: AgentAction;
  writable: boolean;
  onChanged: () => void;
}): ReactNode {
  const closed = action.name === "close_issue";
  const box = useRef<HTMLDivElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  if (!action.undone_at && !(action.can_undo && writable)) return null;
  const undo = async () => {
    setBusy(true);
    setError(null);
    try {
      await undoAgentAction(threadId, action.id);
      box.current?.focus();
    } catch (failure) {
      setError(failure);
    }
    // Refused: what the line says may be old.
    onChanged();
    setBusy(false);
  };
  return (
    <div className="agent-undo" ref={box} tabIndex={-1}>
      {action.undone_at ? (
        <p className="agent-action__line">
          {t("agentAction.undone", { time: formatDateTime(action.undone_at), what: action.name === "close_issue" ? "reopen" : action.input.decision === "merge" ? "merge" : "other" })}
        </p>
      ) : (
        <Button label={closed ? t("agentAction.reopen") : t("agentAction.undo")} aria-label={t(closed ? "agentAction.reopen.label" : "agentAction.undo.label", { issue: action.issue?.identifier ?? action.title })} size="sm" variant="secondary" tooltip={closed ? t("agentAction.reopen.hint") : undefined} isDisabled={busy} isLoading={busy} onClick={() => void undo()} />
      )}
      {error && !action.undone_at ? <p className="agent-action__error" role="alert"><ErrorText error={error} /></p> : null}
    </div>
  );
}

/** An action that is over, or under way, as one line. */
export function SettledAction({ threadId, action, writable, onChanged, onSetUpAgents }: {
  threadId: string;
  action: AgentAction;
  writable: boolean;
  onChanged: () => void;
  /** Starts an agent for the project it created; absent when there is nothing to offer. */
  onSetUpAgents?: () => void;
}): ReactNode {
  const now = useActionIssue(action.id);
  const { running, failed, rejected } = actionWords(action);
  const line = (status: string, lit: boolean, content: ReactNode) => (
    <p className="agent-filed__item">
      <span className="lamp" data-status={status} data-lit={lit ? "true" : undefined} aria-hidden="true" />
      <span className="agent-action__line">{content}</span>
    </p>
  );
  if (action.state === "running" && action.clone_job) {
    return (
      <RunningClone
        job={action.clone_job}
        running={running}
        onStop={writable ? () => decideAgentAction(threadId, action.id, "reject") : undefined}
        onChanged={onChanged}
      />
    );
  }
  // Out of reach: the server keeps its title and texts to itself too.
  if ((taskActionWords(action) || isControlAction(action)) && !action.project?.name) return <HiddenTask />;
  if (checkActionHidden(action) || checkoutActionHidden(action) || bakeOffActionHidden(action)) return <HiddenCheck />;
  if (automationActionHidden(action)) return <HiddenAutomation />;
  if (isLibraryAction(action) && !action.project?.name) return <HiddenLibrary />;
  if (action.sensitive && !action.title && !action.project?.name) return <HiddenCheck />;
  if (action.state === "running") return line("running", true, running);
  if (action.state === "failed") return line("failed", true, <>{failed} {sentence(action.error)}</>);
  if (action.state === "rejected") return line("stopped", false, rejected);
  if (isNoteAction(action)) return <SavedNote action={action} onChanged={onChanged} />;
  if (isLibraryAction(action)) return <LibraryDone action={action} />;
  if (isSettingsAction(action)) return <MadeSettings action={action} />;
  if (isProtectedAction(action)) return <MadeProtected action={action} />;
  if (isTaskDecision(action)) return <MadeTaskDecision action={action} />;
  if (isCredentialAction(action)) return <MadeCredential action={action} />;
  if (isDeleteAction(action)) return <MadeDelete action={action} project={projectName(action)} />;
  if (isAccessAction(action)) return <MadeAccess action={action} />;
  if (projectActionWords(action) && (action.project?.access === "ok" || action.project?.access === "archived")) {
    return <MadeProject project={action.project} unlinked={action.input.unlinked === true} onSetUpAgents={onSetUpAgents} />;
  }
  if (isControlAction(action)) return <MadeControl action={action} project={projectName(action)} />;
  if (taskActionWords(action)) return <MadeTask action={action} project={projectName(action)} onChanged={onChanged} />;
  if (isCheckAction(action)) return <SavedCheck action={action} project={projectName(action)} />;
  if (isCheckoutAction(action)) return <MadeCheckout action={action} project={projectName(action)} />;
  if (isBakeOffAction(action)) return <MadeBakeOff action={action} project={projectName(action)} />;
  if (isAutomationAction(action) && !ranAutomation(action)) return <MadeAutomation action={action} project={projectName(action)} />;
  if (ranAutomation(action) && !automationFilesIssue(action)) return <MadeTask action={action} project={projectName(action)} onChanged={onChanged} />;
  // A saved view is about no issue.
  if (action.name === "save_view" && action.project) {
    return line("done", false, t("agentAction.saveView.done", { title: action.title, project: projectName(action) }));
  }
  const issue = now?.issue ?? action.issue;
  // "Accepted" is for an issue that waited in triage.
  const filed = !action.input.status || action.input.status === "triage" ? now?.state : "";
  if (!issue || !action.project) return line("stopped", false, t("agentAction.gone", { title: action.title }));
  return (
    <>
      <p className="agent-filed__item">
        <IssueLamp status={issue.status} />
        <span className="agent-filed__main">
          <WorkIssueLink projectId={action.project.id} issue={issue} className="agent-filed__link">
            <span className="agent-filed__id">{issue.identifier}</span>
            <span className="agent-filed__name">{issue.title}</span>
          </WorkIssueLink>
        </span>
        <span className="agent-filed__state">
          {t("agentFile.filed.where", {
            state: issueChangeDone(action) || filed || issueStatusLabel(issue.status), project: projectName(action),
          })}
        </span>
      </p>
      {["close_issue", "cancel_issue", "reopen_issue"].includes(action.name) ? <Judgement input={action.input} /> : null}
      {issueChangeHasMore(action) ? <IssueChangeMore action={action} /> : null}
      <UndoAction threadId={threadId} action={action} writable={writable} onChanged={onChanged} />
    </>
  );
}

/** The changes of a turn, and of its attempts before a retry: those stay done. */
export function AgentActions({ threadId, turns, writable, rejectOnly = false, onDecided, agentOffer }: {
  threadId: string;
  /** The turn's openers, the retried ones first. */
  turns: readonly AgentMessage[];
  writable: boolean;
  /** The thread is read-only: a waiting change can only be turned down. */
  rejectOnly?: boolean;
  onDecided: () => void;
  /** What starts an agent for a project an action created, when there is reason to offer one. */
  agentOffer?: (projectId: string) => (() => void) | undefined;
}): ReactNode {
  const titleId = useId();
  const items = useRef(new Map<string, HTMLLIElement>());
  /** The card whose answer was just given here: its result takes the focus. */
  const answered = useRef("");
  const actions = turns.flatMap((turn) => turn.actions ?? []);
  const states = actions.map((action) => `${action.id}:${action.state}`).join();
  useEffect(() => {
    const id = answered.current;
    if (!id || !states.includes(id) || states.includes(`${id}:waiting`)) return;
    answered.current = "";
    if (document.activeElement === document.body || !document.activeElement) items.current.get(id)?.focus();
  }, [states]);
  if (!actions.length) return null;
  // A note is not in Work: it says itself what it is.
  const inWork = actions.filter((action) => !isNoteAction(action));
  const done = inWork.filter((action) => action.state === "done").length;
  return (
    <section className="agent-actions" aria-labelledby={titleId}>
      <h3 className="agent-filed__title" id={titleId}>
        {!inWork.length ? t("agentNotes.title") : done ? t("agentAction.title.done", { count: done }) : t("agentAction.title")}
      </h3>
      <ul className="agent-actions__list">
        {actions.map((action) => (
          <li
            key={action.id}
            tabIndex={-1}
            ref={(node) => {
              if (node) items.current.set(action.id, node);
              else items.current.delete(action.id);
            }}
          >
            {action.state === "waiting" ? (
              <WaitingAction
                threadId={threadId}
                action={action}
                writable={writable}
                rejectOnly={rejectOnly}
                onDecided={() => {
                  answered.current = action.id;
                  onDecided();
                }}
              />
            ) : (
              <SettledAction
                threadId={threadId}
                action={action}
                writable={writable}
                onChanged={onDecided}
                onSetUpAgents={writable && !rejectOnly && action.project ? agentOffer?.(action.project.id) : undefined}
              />
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}
