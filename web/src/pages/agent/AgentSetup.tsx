import { useCallback, useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { Switch } from "@astryxdesign/core/Switch";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { t } from "../../i18n";
import { newClientId } from "../../lib/agentChat";
import {
  chosenProposals, madeBefore, MAX_SETUP_TEXT_BYTES, openProposals, sameDraft, SETUP_LEVELS, SETUP_STAGES, SETUP_STYLES, SETUP_WORK,
  setupScreen, splitResults, type SetupDraft,
} from "../../lib/agentSetup";
import {
  approveProposedAgents, deleteThreadAgentSetup, errorCode, getThreadAgentSetup, proposeAgents, stopProposingAgents, updateThreadAgentSetup,
  type ThreadAgentSetup, type ThreadAgentSetupAnswers, type ThreadAgent,
} from "../../lib/api";
import { formatList } from "../../lib/format";
import { levelLabel } from "./AgentAutonomy";
import { AgentReview, FilesRead, ProposedAgentDialog } from "./AgentSetupReview";
import { setupProblemText, SetupFailure } from "./AgentSetupProblem";

/*
 * From a project without agents to agents the person approved: a few
 * questions, a proposal by the model, a look at it with edits and requested
 * changes, and the agents they want. The server keeps all of it for this
 * person and project alone, so the dialog can be closed at any point; what it
 * shows follows from what is stored there.
 */

/** Polling while a proposal is written and the event stream is down. */
const JOB_FALLBACK_POLL_MS = 1500;
const SAVE_AFTER_MS = 700;

const byteLength = (text: string) => new TextEncoder().encode(text).length;

function workLabel(work: (typeof SETUP_WORK)[number]): string {
  switch (work) {
    case "software":
      return t("agentSetup.work.software");
    case "research":
      return t("agentSetup.work.research");
    case "content":
      return t("agentSetup.work.content");
    case "operations":
      return t("agentSetup.work.operations");
    default:
      return t("agentSetup.work.mixed");
  }
}

function stageLabel(stage: (typeof SETUP_STAGES)[number]): string {
  switch (stage) {
    case "idea":
      return t("agentSetup.stage.idea");
    case "building":
      return t("agentSetup.stage.building");
    default:
      return t("agentSetup.stage.live");
  }
}

function styleLabel(style: (typeof SETUP_STYLES)[number]): string {
  switch (style) {
    case "options":
      return t("agentSetup.style.options");
    case "steps":
      return t("agentSetup.style.steps");
    default:
      return t("agentSetup.style.thorough");
  }
}

/** The answers as the person changes them: saved a moment later, in order,
 * and at once when the dialog closes. */
function useAnswers(projectId: string, stored: SetupDraft | null, onSaved: (setup: ThreadAgentSetup) => void) {
  const [draft, setDraft] = useState<SetupDraft | null>(null);
  const [problem, setProblem] = useState<unknown>(null);
  const latest = useRef<SetupDraft | null>(null);
  const saved = useRef<SetupDraft | null>(null);
  const timer = useRef(0);
  const line = useRef<Promise<boolean>>(Promise.resolve(true));
  const done = useRef(onSaved);
  done.current = onSaved;

  /** Resolves once everything typed so far is stored; false when it is not. */
  const flush = useCallback((): Promise<boolean> => {
    window.clearTimeout(timer.current);
    line.current = line.current.then(async () => {
      const next = latest.current;
      if (!next || (saved.current && sameDraft(next, saved.current))) return true;
      try {
        const setup = await updateThreadAgentSetup(projectId, next);
        saved.current = next;
        setProblem(null);
        done.current(setup);
        return true;
      } catch (error) {
        setProblem(error);
        return false;
      }
    });
    return line.current;
  }, [projectId]);
  useEffect(() => () => void flush(), [flush]);

  const change = (next: SetupDraft) => {
    saved.current ??= stored;
    latest.current = next;
    setDraft(next);
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => void flush(), SAVE_AFTER_MS);
  };
  /** Drops what is typed, after a save that is on its way. */
  const forget = async () => {
    window.clearTimeout(timer.current);
    latest.current = null;
    await line.current;
    saved.current = null;
    setDraft(null);
    setProblem(null);
  };
  return { draft: draft ?? stored, problem, change, flush, forget };
}

export function AgentSetupDialog({ projectId, project, admin, live, pollMs, onClose, onManual, onCreated }: {
  projectId: string;
  /** Its name; undefined while the list does not know it yet. */
  project: string | undefined;
  admin: boolean;
  /** The event stream is open. */
  live: boolean;
  pollMs: number;
  onClose: () => void;
  /** The person makes an agent themselves instead. */
  onManual: () => void;
  /** The agents there are now; `done` once nothing is left to say about the others. */
  onCreated: (agents: ThreadAgent[], done: boolean) => void;
}): ReactNode {
  const formId = useId();
  const refresh = useEventRefresh((event) => event.type === "thread.updated" && !event.thread_id, 60, 250);
  const [pending, setPending] = useState(false);
  const read = useApi((signal) => getThreadAgentSetup(projectId, signal), [projectId, refresh], {
    pollMs: pending && !live ? JOB_FALLBACK_POLL_MS : pollMs, scope: projectId,
  });
  const setup = read.data;
  const job = setup?.job;
  const answers = useAnswers(projectId, setup && { answers: setup.answers, scan: setup.scan }, read.setData);
  /** The person went back to the questions while there is a proposal. */
  const [asking, setAsking] = useState(false);
  useEffect(() => {
    setPending(job?.state === "pending");
    // Also one started in another tab: its result is what comes next.
    if (job?.state === "pending") setAsking(false);
  }, [job?.state]);
  /** The change as typed; null shows what an ended request asked for. */
  const [change, setChange] = useState<string | null>(null);
  const changeText = change ?? (job && job.state !== "pending" ? job.request : undefined) ?? "";
  const [left, setLeft] = useState<ReadonlySet<string>>(new Set());
  const [failures, setFailures] = useState<ReadonlyMap<string, string>>(new Map());
  const [editing, setEditing] = useState<string | null>(null);
  const [startingOver, setStartingOver] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);

  const screen = setup && setupScreen(setup, asking);
  // The button that led to another screen is gone with the old one: the
  // focus goes to what the new one is about.
  const heading = useRef<HTMLHeadingElement>(null);
  const shown = useRef(screen);
  useEffect(() => {
    if (shown.current && screen && shown.current !== screen) heading.current?.focus();
    shown.current = screen;
  }, [screen]);

  const run = async (work: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    try {
      await work();
    } catch (error) {
      setProblem(setupProblemText(error));
      read.refresh();
    } finally {
      setBusy(false);
    }
  };

  // One client id per attempt: a retry after a lost answer starts nothing twice.
  const attempt = useRef<{ what: string; id: string } | null>(null);
  const propose = (request: string) => run(async () => {
    if (!setup || !(await answers.flush())) return;
    const what = JSON.stringify([setup.revision, request]);
    if (attempt.current?.what !== what) attempt.current = { what, id: newClientId() };
    try {
      const next = await proposeAgents(projectId, { client_id: attempt.current.id, revision: setup.revision, ...(request ? { request } : {}) });
      attempt.current = null;
      read.setData(next);
      setAsking(false);
      setChange(null);
      setFailures(new Map());
    } catch (error) {
      if (errorCode(error) !== "offline") attempt.current = null;
      throw error;
    }
  });
  const stop = () => run(async () => read.setData(await stopProposingAgents(projectId)));
  const approve = () => run(async () => {
    if (!setup) return;
    const { results } = await approveProposedAgents(projectId, chosenProposals(setup, left));
    const { made, failed } = splitResults(results);
    setFailures(new Map(failed.map((result) => [result.id, setupProblemText(result.error)])));
    onCreated(made, !failed.length);
    if (!failed.length) return;
    read.refresh();
    heading.current?.focus();
  });
  const startOver = () => run(async () => {
    await answers.forget();
    await deleteThreadAgentSetup(projectId);
    setStartingOver(false);
    setAsking(false);
    setChange(null);
    setFailures(new Map());
    read.refresh();
  });

  const title = project ? t("agentSetup.title", { project }) : t("agentSetup.titleUnknown");
  const name = project ?? t("agentSetup.thisProject");
  if (!setup || !screen) {
    return (
      <Dialog open onClose={onClose} title={title} footer={<Button label={t("common.close")} variant="ghost" onClick={onClose} />}>
        {read.error ? <p role="alert"><ErrorText error={read.error} /></p> : <p role="status">{t("common.loading")}</p>}
      </Dialog>
    );
  }

  const draft = answers.draft ?? { answers: setup.answers, scan: setup.scan };
  const goalTooLong = byteLength(draft.answers.goal?.trim() ?? "") > MAX_SETUP_TEXT_BYTES;
  const answer = (next: Partial<ThreadAgentSetupAnswers>) => answers.change({ ...draft, answers: { ...draft.answers, ...next } });
  const open = openProposals(setup);
  const chosen = chosenProposals(setup, left);
  const manual = <Button label={t("agentSetup.byHand")} variant="ghost" isDisabled={busy} onClick={onManual} />;
  const earlier = madeBefore(setup, screen);
  const before = earlier.length ? (
    <p className="agent-setup__note">
      {t("agentSetup.madeBefore", { count: earlier.length, names: formatList(earlier.map((made) => made.name)) })}
    </p>
  ) : null;
  const failure = job?.state === "failed" ? <SetupFailure job={job} admin={admin} scanned={setup.scan} /> : null;

  const screens = {
    questions: {
      footer: (
        <>
          {open.length
            ? <Button label={t("agentSetup.backToProposal")} variant="ghost" isDisabled={busy} onClick={() => setAsking(false)} />
            : manual}
          <Button
            label={busy ? t("agentSetup.starting") : open.length ? t("agentSetup.proposeAgain") : t("agentSetup.propose")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy || goalTooLong}
          />
        </>
      ),
      body: (
        <form
          id={formId}
          noValidate
          onSubmit={(event: FormEvent) => {
            event.preventDefault();
            if (!goalTooLong) void propose("");
          }}
        >
          <VStack gap={5}>
            <div className="agent-setup__intro">
              <h3 className="agent-setup__heading" ref={heading} tabIndex={-1}>{t("agentSetup.questions")}</h3>
              <p className="agent-setup__note">{t("agentSetup.questions.hint")}</p>
              {before}
              {open.length ? <p className="agent-setup__note">{t("agentSetup.replaces")}</p> : null}
            </div>
            <TextArea
              label={t("agentSetup.goal")}
              description={t("agentSetup.goal.hint")}
              rows={3}
              value={draft.answers.goal ?? ""}
              onChange={(goal) => answer({ goal })}
              isDisabled={busy}
              status={goalTooLong ? { type: "error", message: t("agentSetup.tooLong") } : undefined}
            />
            <div className="agent-setup__choices">
              <Selector
                label={t("agentSetup.work")}
                value={draft.answers.work ?? ""}
                onChange={(next) => answer({ work: SETUP_WORK.find((work) => work === next) })}
                isDisabled={busy}
                options={[{ value: "", label: t("agentSetup.skip") }, ...SETUP_WORK.map((work) => ({ value: work, label: workLabel(work) }))]}
              />
              <Selector
                label={t("agentSetup.stage")}
                value={draft.answers.stage ?? ""}
                onChange={(next) => answer({ stage: SETUP_STAGES.find((stage) => stage === next) })}
                isDisabled={busy}
                options={[{ value: "", label: t("agentSetup.skip") }, ...SETUP_STAGES.map((stage) => ({ value: stage, label: stageLabel(stage) }))]}
              />
              <Selector
                label={t("agentSetup.style")}
                value={draft.answers.style ?? ""}
                onChange={(next) => answer({ style: SETUP_STYLES.find((style) => style === next) })}
                isDisabled={busy}
                options={[{ value: "", label: t("agentSetup.skip") }, ...SETUP_STYLES.map((style) => ({ value: style, label: styleLabel(style) }))]}
              />
              <Selector
                label={t("agentAutonomy.label")}
                value={draft.answers.autonomy ?? ""}
                onChange={(next) => answer({ autonomy: SETUP_LEVELS.find((level) => level === next) })}
                isDisabled={busy}
                options={[{ value: "", label: t("agentSetup.skip") }, ...SETUP_LEVELS.map((level) => ({ value: level, label: levelLabel(level) }))]}
              />
            </div>
            <p className="agent-setup__note">{t("agentSetup.autonomy.hint")}</p>
            {setup.scan_offered ? (
              <Switch
                label={t("agentSetup.scan")}
                description={t("agentSetup.scan.hint")}
                value={draft.scan}
                onChange={(scan) => answers.change({ ...draft, scan })}
                isDisabled={busy}
                width="100%"
              />
            ) : null}
            {answers.problem ? <Banner status="error" title={t("agentSetup.notSaved", { reason: setupProblemText(answers.problem) })} /> : null}
            {problem ? <Banner status="error" title={problem} /> : null}
            <div className="agent-setup__private">
              <p className="agent-setup__note">{t("agentSetup.private")}</p>
              {setup.updated_at ? <Button label={t("agentSetup.startOver")} size="sm" variant="ghost" isDisabled={busy} onClick={() => setStartingOver(true)} /> : null}
            </div>
          </VStack>
        </form>
      ),
    },
    writing: {
      footer: (
        <>
          <Button label={t("common.close")} variant="ghost" onClick={onClose} />
          <Button label={t("agentSetup.stop")} variant="secondary" isDisabled={busy} onClick={() => void stop()} />
        </>
      ),
      body: (
        <VStack gap={4}>
          <div className="agent-setup__writing">
            <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" />
            <h3 className="agent-setup__heading" ref={heading} tabIndex={-1}>
              {job?.request ? t("agentSetup.writing.change") : t("agentSetup.writing", { project: name })}
            </h3>
          </div>
          {job?.request ? <blockquote className="agent-setup__asked">{job.request}</blockquote> : null}
          <p className="agent-setup__note">{t("agentSetup.writing.hint")}</p>
          {problem ? <Banner status="error" title={problem} /> : null}
        </VStack>
      ),
    },
    failed: {
      footer: (
        <>
          {manual}
          <Button label={busy ? t("agentSetup.starting") : t("common.retry")} variant="primary" isDisabled={busy} onClick={() => void propose(job?.request ?? "")} />
        </>
      ),
      body: (
        <VStack gap={4}>
          <h3 className="agent-setup__heading" ref={heading} tabIndex={-1}>{t("agentSetup.failed")}</h3>
          <Banner status="error" title={failure} />
          {problem ? <Banner status="error" title={problem} /> : null}
          <div className="agent-setup__private">
            <p className="agent-setup__note">{t("agentSetup.failed.kept")}</p>
            <Button label={t("agentSetup.changeAnswers")} size="sm" variant="ghost" isDisabled={busy} onClick={() => setAsking(true)} />
          </div>
        </VStack>
      ),
    },
    review: {
      footer: (
        <>
          <Button label={t("agentSetup.changeAnswers")} variant="ghost" isDisabled={busy} onClick={() => setAsking(true)} />
          <Button
            label={t("agentSetup.create", { count: chosen.length })}
            variant="primary"
            isDisabled={busy || !chosen.length}
            onClick={() => void approve()}
          />
        </>
      ),
      body: (
        <VStack gap={5}>
          <div className="agent-setup__intro">
            <h3 className="agent-setup__heading" ref={heading} tabIndex={-1}>{t("agentSetup.proposed", { count: open.length })}</h3>
            {setup.summary ? <p>{setup.summary}</p> : null}
            <p className="agent-setup__note">{t("agentSetup.proposed.hint", { project: name })}</p>
            {before}
          </div>
          {failure ? (
            <Banner
              status="error"
              title={job?.request ? t("agentSetup.failed.change") : t("agentSetup.failed.again")}
              description={
                <>
                  {failure}
                  <span className="agent-setup__ways">
                    <Button label={t("common.retry")} size="sm" variant="secondary" isDisabled={busy} onClick={() => void propose(job?.request ?? "")} />
                    <Button label={t("agentSetup.byHand")} size="sm" variant="ghost" isDisabled={busy} onClick={onManual} />
                  </span>
                </>
              }
              isDismissable
              onDismiss={() => void stop()}
            />
          ) : null}
          {failures.size ? <Banner status="error" title={t("agentSetup.someFailed", { count: failures.size })} /> : null}
          {problem ? <Banner status="error" title={problem} /> : null}
          <AgentReview
            agents={setup.agents}
            left={left}
            failures={failures}
            disabled={busy}
            onLeave={(id, out) => setLeft((current) => {
              const next = new Set(current);
              if (out) next.add(id);
              else next.delete(id);
              return next;
            })}
            onEdit={setEditing}
          />
          <FilesRead setup={setup} />
          <form
            className="agent-setup__change"
            onSubmit={(event: FormEvent) => {
              event.preventDefault();
              if (changeText.trim()) void propose(changeText.trim());
            }}
          >
            <TextArea
              label={t("agentSetup.change")}
              description={t("agentSetup.change.hint")}
              rows={2}
              value={changeText}
              onChange={setChange}
              isDisabled={busy}
              status={byteLength(changeText.trim()) > MAX_SETUP_TEXT_BYTES ? { type: "error", message: t("agentSetup.tooLong") } : undefined}
            />
            <Button
              label={busy ? t("agentSetup.starting") : t("agentSetup.change.send")}
              type="submit"
              variant="secondary"
              isDisabled={busy || !changeText.trim() || byteLength(changeText.trim()) > MAX_SETUP_TEXT_BYTES}
            />
          </form>
        </VStack>
      ),
    },
  }[screen];

  const edited = editing ? setup.agents.find((agent) => agent.id === editing) : undefined;
  return (
    <>
      <Dialog open onClose={onClose} title={title} description={t("agentSetup.description")} footer={screens.footer}>
        {screens.body}
      </Dialog>
      {edited ? (
        // On top of the proposal: closing it goes back there, and the focus to where it was.
        <ProposedAgentDialog
          key={edited.id}
          projectId={projectId}
          revision={setup.revision}
          agent={edited}
          onClose={() => setEditing(null)}
          onSaved={(next) => {
            read.setData(next);
            setEditing(null);
            setFailures((current) => new Map([...current].filter(([id]) => id !== edited.id)));
          }}
        />
      ) : null}
      {startingOver ? (
        <ConfirmDialog
          open
          title={t("agentSetup.startOver.title")}
          description={t("agentSetup.startOver.text")}
          confirmLabel={t("agentSetup.startOver")}
          tone="danger"
          busy={busy}
          error={problem}
          onConfirm={() => void startOver()}
          onClose={() => {
            setStartingOver(false);
            setProblem(null);
          }}
        />
      ) : null}
    </>
  );
}
