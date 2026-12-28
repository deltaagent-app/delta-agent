import { useId, useLayoutEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { MultiSelector } from "@astryxdesign/core/MultiSelector";
import { Switch } from "@astryxdesign/core/Switch";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { byteLength } from "../../lib/agentChat";
import {
  createThreadAgent, deleteThreadAgent, dismissAgentLinksNotice, errorMessage, updateThreadAgent, type ThreadAgent,
} from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { formatList } from "../../lib/format";
import { choicePatch, sameChoice } from "../../lib/chatChoice";
import { projectNames } from "../../lib/agentGroups";
import { useProject } from "../../lib/project";
import {
  DEFAULT_AUTONOMY, MAX_AGENT_INSTRUCTION_BYTES, MAX_AGENT_NAME, MAX_AGENT_PROJECTS,
} from "../../lib/threadAgents";
import { useViewer } from "../../lib/viewer";
import { AgentActivityField } from "./AgentActivity";
import { AutonomyFields } from "./AgentAutonomy";
import { PauseField } from "./AgentLimits";
import { AgentNotesField } from "./AgentNotes";
import { AgentModelDefault } from "./ChatModel";
import { ClosingFields, closingOf } from "./CloseTasks";

/* The agents a person uses in Agent mode: the list in the sidebar, and the
   dialog that makes, changes, shares and deletes one of their own. Someone
   else's opens SharedAgentDialog (SharedAgent.tsx). */

type LinkedProject = ThreadAgent["projects"][number];

/** A linked project in words: its name, or why it has none. */
export function projectLabel(project: LinkedProject): string {
  switch (project.access) {
    case "ok":
      return project.name ?? project.id;
    case "archived":
      return project.name ? t("workSources.used.archivedName", { name: project.name }) : t("workSources.access.archived");
    case "missing":
      return t("workSources.access.missing");
    default:
      return t("workSources.access.none");
  }
}

/** What an agent works on, in words; without one, the built-in agent. */
export function agentScope(agent: ThreadAgent | undefined): string {
  if (!agent) return t("threadAgents.scope.all");
  const [first, ...rest] = agent.projects;
  if (!first) return t("threadAgents.scope.none");
  return rest.length ? t("threadAgents.scope.count", { count: agent.projects.length }) : projectLabel(first);
}

/** Marks a shared agent in words: whose it is, or that others can use the person's own. */
function sharedLabel(agent: ThreadAgent | undefined): string {
  if (!agent?.shared) return "";
  return agent.owner ? t("threadAgents.shared.by", { owner: agent.owner }) : t("threadAgents.shared.mine");
}

/** Draws an agent of the list as an <li>. */
export type AgentRow = (agent: ThreadAgent) => ReactNode;

/** How many threads of an agent or a group need the person. */
export function NeedsCount({ count }: { count: number }): ReactNode {
  return count ? (
    <span className="agent-agents__needs">
      <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
      <span aria-hidden="true">{count}</span>
      <span className="sr-only">{t("agentInbox.count", { count })}</span>
    </span>
  ) : null;
}

/**
 * One agent: choosing it filters the inbox to its threads. Its projects stand
 * beside its name, or the first and how many more when they do not fit; that
 * number unfolds them all.
 */
function AgentItem({ id, name, agent, paused, pressed, needs, writable, onSelect, onOpenSettings }: {
  id: string;
  name: string;
  /** Absent for the built-in one. */
  agent?: ThreadAgent;
  paused?: boolean;
  pressed: boolean;
  needs: number;
  writable: boolean;
  onSelect: () => void;
  onOpenSettings: () => void;
}): ReactNode {
  const listId = useId();
  const names = agent ? projectNames(agent) : [];
  const all = formatList(names, { type: "conjunction" });
  const box = useRef<HTMLSpanElement>(null);
  const measure = useRef<HTMLSpanElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const [cut, setCut] = useState(false);
  const [unfolded, setUnfolded] = useState(false);
  const more = names.length > 1 && cut;
  useLayoutEffect(() => {
    const room = box.current;
    if (!room) return;
    // The button for the rest takes room of its own, which counts as free.
    const check = () => setCut((measure.current?.offsetWidth ?? 0) > room.clientWidth + (toggle.current?.offsetWidth ?? 0));
    check();
    const observer = new ResizeObserver(check);
    observer.observe(room);
    return () => observer.disconnect();
  }, [all]);
  const shared = sharedLabel(agent);
  const changes = writable && !agent?.owner;
  const open = changes ? t("threadAgents.edit", { name }) : t("threadAgents.view", { name });
  const scope = agent ? (names.length ? "" : t("threadAgents.scope.none")) : t("threadAgents.scope.all");
  return (
    <li className="agent-agents__row" data-agent={id}>
      <button type="button" className="agent-agents__pick" aria-pressed={pressed} onClick={onSelect}>
        <span className="agent-agents__line">
          <span className="agent-threads__name" title={name}>{name}</span>
          {names.length ? (
            <span className="agent-agents__projects" ref={box} title={all} data-single={names.length === 1 || undefined}>
              <span aria-hidden="true">{more ? names[0] : all}</span>
              <span className="sr-only">{t("threadAgents.projects.named", { names: all })}</span>
              <span className="agent-agents__measure" ref={measure} aria-hidden="true">{all}</span>
            </span>
          ) : null}
        </span>
        <NeedsCount count={needs} />
        {scope ? <span className="agent-agents__scope"><span>{scope}</span></span> : null}
        {shared ? (
          <span className="agent-agents__scope" title={shared}>
            <Icon name="user" size={11} />
            <span>{shared}</span>
          </span>
        ) : null}
        {paused ? (
          <span className="agent-agents__scope">
            <Icon name="pause" size={11} />
            <span>{t("agentPause.marker")}</span>
          </span>
        ) : null}
      </button>
      {more ? (
        <button
          type="button"
          ref={toggle}
          className="agent-threads__toggle agent-agents__more"
          aria-expanded={unfolded}
          aria-controls={unfolded ? listId : undefined}
          aria-label={t("threadAgents.projects.more", { count: names.length - 1, name })}
          title={all}
          onClick={() => setUnfolded((value) => !value)}
        >
          {t("threadAgents.projects.moreShort", { count: names.length - 1 })}
        </button>
      ) : null}
      {agent || writable ? (
        <IconButton
          label={open}
          tooltip={open}
          variant="ghost"
          size="sm"
          icon={<Icon name={changes ? "edit" : "file"} size={13} />}
          aria-haspopup="dialog"
          onClick={onOpenSettings}
        />
      ) : null}
      {more && unfolded ? (
        <ul className="agent-agents__all" id={listId} aria-label={t("threadAgents.projects")}>
          {names.map((project) => <li key={project}>{project}</li>)}
        </ul>
      ) : null}
    </li>
  );
}

/**
 * The agents, below the inbox: a section that folds away, with the built-in
 * agent on top.
 */
export function AgentList({
  error,
  open,
  onToggle,
  filter,
  needs,
  total,
  only,
  writable,
  onSelect,
  onNew,
  onEdit,
  onEditBuiltin,
  builtinPaused,
  actions,
  children,
}: {
  error?: unknown;
  open: boolean;
  onToggle: () => void;
  /** The agent the inbox shows the threads of; null for all of them. */
  filter: string | null;
  /** By thread agent key, how many threads need the person. */
  needs: (id: string) => number;
  /** The threads of the listed agents that need the person, for the folded section. */
  total: number;
  /** The person has no agent but the built-in one. */
  only: boolean;
  writable: boolean;
  onSelect: (id: string) => void;
  onNew: () => void;
  onEdit: (agent: ThreadAgent) => void;
  onEditBuiltin: () => void;
  builtinPaused?: boolean;
  /** Beside New agent. */
  actions?: ReactNode;
  /** The agents under the built-in one, given how to draw a row. */
  children: (row: AgentRow) => ReactNode;
}): ReactNode {
  const titleId = useId();
  const bodyId = useId();
  const draw = (id: string, name: string, agent?: ThreadAgent) => (
    <AgentItem
      key={id}
      id={id}
      name={name}
      agent={agent}
      paused={agent ? agent.paused : builtinPaused}
      pressed={id === filter}
      needs={needs(id)}
      writable={writable}
      onSelect={() => onSelect(id)}
      onOpenSettings={() => (agent ? onEdit(agent) : onEditBuiltin())}
    />
  );
  return (
    <section aria-labelledby={titleId} className="agent-agents">
      <h2 className="agent-agents__heading">
        <button type="button" className="agent-groups__toggle" aria-expanded={open} aria-controls={open ? bodyId : undefined} onClick={onToggle}>
          <Icon name="chevron-right" size={11} />
          <span className="section__title" id={titleId}>{t("threadAgents.title")}</span>
          {open ? null : <NeedsCount count={total} />}
        </button>
      </h2>
      {error ? <p role="alert" className="agent-threads__status"><ErrorText error={error} /></p> : null}
      {open ? (
        <div className="agent-agents__body" id={bodyId}>
          {writable ? (
            <div className="agent-agents__make">
              <button type="button" className="agent-threads__toggle" aria-haspopup="dialog" onClick={onNew}>
                {t("threadAgents.new")}
              </button>
              {actions}
            </div>
          ) : null}
          <ul className="agent-threads__list">{draw("", t("threadAgents.general"))}</ul>
          {only ? <p className="agent-threads__status">{t("threadAgents.explain")}</p> : null}
          {children((agent) => draw(agent.id, agent.name, agent))}
        </div>
      ) : null}
    </section>
  );
}

/**
 * Agents from before links reached every project and reach none now: says so
 * once, with a way to link projects. Each agent leaves it when it gets a
 * project; dismissing ends it for all of them, on the server.
 */
export function LinksNotice({ agents, onEdit, onDismissed }: {
  agents: readonly ThreadAgent[];
  onEdit: (agent: ThreadAgent) => void;
  onDismissed: () => void;
}): ReactNode {
  const titleId = useId();
  const [busy, setBusy] = useState(false);
  const affected = agents.filter((agent) => agent.links_notice);
  const next = affected[0];
  if (!next) return null;
  const dismiss = async () => {
    setBusy(true);
    try {
      await dismissAgentLinksNotice();
      onDismissed();
    } catch (failure) {
      toast.error(errorMessage(failure));
      setBusy(false);
    }
  };
  return (
    <section className="agent-notice agent-links-notice" data-tone="paused" aria-labelledby={titleId}>
      <div className="agent-notice__text">
        <h2 className="agent-links-notice__title" id={titleId}>
          {t("threadAgents.notice.title", { count: affected.length, name: next.name })}
        </h2>
        <p>{t("threadAgents.notice.text")}</p>
      </div>
      <span className="agent-notice__actions">
        <Button
          label={t("threadAgents.notice.link", { name: next.name })}
          size="sm"
          variant="secondary"
          aria-haspopup="dialog"
          isDisabled={busy}
          onClick={() => onEdit(next)}
        />
        <Button label={t("threadAgents.notice.dismiss")} size="sm" variant="ghost" isDisabled={busy} onClick={() => void dismiss()} />
      </span>
    </section>
  );
}

/**
 * The projects an agent is linked to. The picker holds the ones the person
 * can open; a link to any other project is listed under it and goes only
 * when they remove it.
 */
function LinkedProjectsField({ linked, known, disabled, onChange }: {
  linked: readonly string[];
  /** The agent's saved links, with what the person may see of each. */
  known: readonly LinkedProject[];
  disabled: boolean;
  onChange: (next: string[]) => void;
}): ReactNode {
  const closedId = useId();
  const picker = useRef<HTMLElement>(null);
  const { activeProjects } = useProject();
  const options = useMemo(() => activeProjects.map((project) => ({ value: project.id, label: project.name })), [activeProjects]);
  const open = linked.filter((id) => options.some((option) => option.value === id));
  const closed = linked.filter((id) => !open.includes(id));
  const tooMany = linked.length > MAX_AGENT_PROJECTS;
  return (
    <div className="agent-agents__links">
      <MultiSelector
        ref={picker}
        label={t("threadAgents.projects")}
        description={t("threadAgents.projects.hint")}
        placeholder={t("threadAgents.projects.placeholder")}
        options={options}
        value={open}
        onChange={(next) => onChange([...next, ...closed])}
        triggerDisplay="labels"
        formatValue={(items) => {
          const names = formatList(items.map((item) => item.label), { type: "unit" });
          return items.length > 1 ? t("threadAgents.projects.chosen", { count: items.length, names }) : names;
        }}
        hasSearch
        searchPlaceholder={t("threadAgents.projects.search")}
        emptySearchText={t("threadAgents.projects.noMatch")}
        emptyText={t("threadAgents.projects.empty")}
        presentation="adaptive"
        width="100%"
        isDisabled={disabled}
        status={tooMany ? { type: "error", message: t("threadAgents.projects.tooMany", { max: MAX_AGENT_PROJECTS }) } : undefined}
      />
      {closed.length ? (
        <>
          <p className="agent-agents__hint" id={closedId}>{t("threadAgents.projects.closed", { count: closed.length })}</p>
          <ul className="agent-agents__closed" aria-labelledby={closedId}>
            {closed.map((id) => {
              const name = projectLabel(known.find((project) => project.id === id) ?? { id, access: "no_access" });
              return (
                <li key={id} className="tag-chip agent-worksources__chip" data-access="closed">
                  <Icon name="folder" size={12} />
                  <span className="agent-worksources__name">{name}</span>
                  <button
                    type="button"
                    className="agent-worksources__remove"
                    aria-label={t("workSources.remove", { name })}
                    title={t("workSources.remove", { name })}
                    disabled={disabled}
                    onClick={() => {
                      onChange(linked.filter((other) => other !== id));
                      picker.current?.focus();
                    }}
                  >
                    <Icon name="close" size={11} />
                  </button>
                </li>
              );
            })}
          </ul>
        </>
      ) : null}
    </div>
  );
}

/** Makes an agent, or changes one of the person's own, its projects and its sharing. */
export function AgentDialog({
  agent,
  projectId,
  writable,
  onClose,
  onSaved,
  onDeleted,
}: {
  /** The agent to change; absent for a new one. */
  agent?: ThreadAgent;
  /** A project a new agent starts linked to. */
  projectId?: string;
  writable: boolean;
  onClose: () => void;
  onSaved: (agent: ThreadAgent, created: boolean) => void;
  onDeleted: (id: string) => void;
}): ReactNode {
  const formId = useId();
  const [name, setName] = useState(agent?.name ?? "");
  const [instructions, setInstructions] = useState(agent?.instructions ?? "");
  const [autonomy, setAutonomy] = useState(agent?.autonomy ?? DEFAULT_AUTONOMY);
  const [limits, setLimits] = useState(agent?.limits ?? {});
  const [closes, setCloses] = useState(closingOf(agent));
  const [choice, setChoice] = useState(agent?.choice);
  // The links as the person changed them; null saves none, so the ones the
  // agent has stay whatever happened to those projects meanwhile.
  const [changed, setChanged] = useState<string[] | null>(!agent && projectId ? [projectId] : null);
  const linked = changed ?? agent?.projects.map((project) => project.id) ?? [];
  // Shared with the members of its projects: without accounts there are none,
  // and without a project nobody it could be shared with.
  const { accounts } = useViewer();
  const [sharing, setSharing] = useState(Boolean(agent?.shared));
  const shared = sharing && linked.length > 0;
  const unshares = Boolean(agent?.shared) && !shared;
  const [unsharing, setUnsharing] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);
  const tooLong = byteLength(instructions.trim()) > MAX_AGENT_INSTRUCTION_BYTES;
  const invalid = !name.trim() || tooLong || linked.length > MAX_AGENT_PROJECTS;

  const run = async (work: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await work();
    } catch (failure) {
      setError(errorMessage(failure));
      setBusy(false);
    }
  };
  const store = () =>
    void run(async () => {
      const input = {
        name, instructions, autonomy, limits, ...closes,
        ...(changed ? { project_ids: changed } : {}),
        ...(sameChoice(choice, agent?.choice) ? {} : { choice: choicePatch(choice) }),
        ...(shared !== Boolean(agent?.shared) ? { shared } : {}),
      };
      const saved = agent ? await updateThreadAgent(agent.id, input) : await createThreadAgent(input);
      onSaved(saved, !agent);
    });
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (busy || !writable || invalid) return;
    if (unshares) setUnsharing(true);
    else store();
  };

  if (agent && deleting) {
    return (
      <ConfirmDialog
        open
        title={t("threadAgents.delete.title", { name: agent.name })}
        description={[
          t("threadAgents.delete.description", { count: agent.threads }),
          agent.shared ? t("threadAgents.delete.shared") : "",
        ].filter(Boolean).join(" ")}
        confirmLabel={t("threadAgents.delete.confirm")}
        tone="danger"
        busy={busy}
        error={error}
        onConfirm={() => void run(async () => {
          await deleteThreadAgent(agent.id);
          toast.success(t("threadAgents.delete.done", { name: agent.name }));
          onDeleted(agent.id);
        })}
        onClose={() => {
          setDeleting(false);
          setError(null);
        }}
      />
    );
  }

  return (
    <>
      <Dialog
        open
        onClose={onClose}
        title={agent ? agent.name : t("threadAgents.new")}
        description={t("threadAgents.dialog.description")}
        footer={
          writable ? (
            <>
              {agent ? (
                <Button label={t("threadAgents.delete.confirm")} variant="ghost" isDisabled={busy} onClick={() => setDeleting(true)} />
              ) : null}
              <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
              <Button
                label={busy ? t("common.saving") : agent ? t("common.save") : t("threadAgents.create")}
                variant="primary"
                type="submit"
                form={formId}
                isDisabled={busy || invalid}
              />
            </>
          ) : (
            <Button label={t("common.close")} variant="ghost" onClick={onClose} />
          )
        }
      >
        <form id={formId} onSubmit={submit} noValidate>
          <VStack gap={5}>
            {agent ? <PauseField agentId={agent.id} paused={agent.paused} writable={writable} /> : null}
            <TextInput
              label={t("threadAgents.name")}
              value={name}
              onChange={setName}
              maxLength={MAX_AGENT_NAME}
              isDisabled={busy || !writable}
              hasAutoFocus={!agent}
            />
            {writable ? (
              <LinkedProjectsField linked={linked} known={agent?.projects ?? []} disabled={busy} onChange={setChanged} />
            ) : (
              <div className="agent-agents__links">
                <h3 className="agent-agents__label">{t("threadAgents.projects")}</h3>
                <p>{agent?.projects.length ? formatList(agent.projects.map(projectLabel), { type: "conjunction" }) : t("threadAgents.scope.none")}</p>
                <p className="agent-agents__hint">{t("threadAgents.projects.hint")}</p>
              </div>
            )}
            {accounts ? (
              <Switch
                label={t("threadAgents.share")}
                description={linked.length ? t("threadAgents.share.hint") : t("threadAgents.share.needsProject")}
                value={shared}
                onChange={setSharing}
                isDisabled={busy || !writable || !linked.length}
                width="100%"
              />
            ) : null}
            <AutonomyFields value={autonomy} onChange={setAutonomy} limits={limits} onLimitsChange={setLimits} projectIds={linked} isDisabled={busy || !writable} />
            <ClosingFields value={closes} onChange={setCloses} shared={shared} isDisabled={busy || !writable} />
            {writable ? <AgentModelDefault agentId={agent?.id ?? ""} shared={shared} value={choice} onChange={setChoice} disabled={busy} /> : null}
            <TextArea
              label={t("threadAgents.instructions")}
              description={t("threadAgents.instructions.hint")}
              isOptional
              rows={6}
              value={instructions}
              onChange={setInstructions}
              isDisabled={busy || !writable}
              status={tooLong ? { type: "error", message: t("threadAgents.instructions.tooLong") } : undefined}
            />
            {error ? <Banner status="error" title={error} /> : null}
          </VStack>
        </form>
        {agent ? <AgentActivityField agent={agent} writable={writable} onLeave={onClose} /> : null}
        {agent ? <AgentNotesField agent={{ id: agent.id, name: agent.name, linked: agent.projects.map(({ id }) => id) }} writable={writable} onLeave={onClose} /> : null}
      </Dialog>
      {agent && unsharing ? (
        // On top of the form: Cancel goes back to it, and focus to where it was.
        <ConfirmDialog
          open
          title={t("threadAgents.unshare.title", { name: agent.name })}
          description={linked.length ? t("threadAgents.unshare.text") : t("threadAgents.unshare.lastProject")}
          confirmLabel={t("threadAgents.unshare.confirm")}
          busy={busy}
          error={error}
          onConfirm={store}
          onClose={() => {
            setUnsharing(false);
            setError(null);
          }}
        />
      ) : null}
    </>
  );
}
