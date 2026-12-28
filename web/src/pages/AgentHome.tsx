import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { ErrorText } from "../components/ErrorText";
import { MarkdownCodeTextContext, MarkdownImagesContext } from "../components/Markdown";
import { useApi } from "../hooks/useApi";
import { useCollapsedGroups } from "../hooks/useCollapsedGroups";
import { useEventRefresh } from "../hooks/useEventRefresh";
import type { StreamStatus } from "../hooks/useEventStream";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import {
  errorMessage, listThreadAgentGroups, listThreadAgents, updateThreadAgentGroup, type AgentThread, type BuiltinAgent, type ThreadAgent, type ThreadAgentGroup,
} from "../lib/api";
import { demoScopedKey } from "../lib/demo";
import { threadHref, userKey, type ModeSession } from "../lib/modes";
import { useNarrowAgent } from "../lib/narrow";
import { groupsWith, needsOf } from "../lib/agentGroups";
import { useProject } from "../lib/project";
import { agentSetupProject } from "../lib/namedAgents";
import { useLocation, useNavigate } from "../lib/router";
import { useKeyboard } from "../lib/shortcuts";
import { chosenAgentId, DEFAULT_AUTONOMY, withNewAgent } from "../lib/threadAgents";
import { canOperate, isAdmin, useViewer } from "../lib/viewer";
import { AgentControlsContext } from "./agent/AgentLimits";
import { AgentGroupDialog, AgentGroups, DeleteAgentGroup, type SavedInDialog } from "./agent/AgentGroups";
import { LostAgentNotes } from "./agent/AgentNotes";
import { ChatPane } from "./agent/ChatPane";
import { ChooseSetupProject } from "./agent/ChooseSetupProject";
import { ReportPane } from "./agent/ReportPane";
import { BuiltinAgentDialog } from "./agent/AgentAutonomy";
import { SharedAgentDialog } from "./agent/SharedAgent";
import { AgentSetupDialog } from "./agent/AgentSetup";
import { AgentDialog, AgentList, LinksNotice } from "./agent/ThreadAgents";
import { ThreadList } from "./agent/ThreadList";

/** The key of the folded section of agents, beside those of the groups. */
const AGENTS_SECTION = "agents";

/**
 * Agent mode: private conversations for asking, brainstorming and drafting.
 * The thread list stays put while threads change; the conversation pane is
 * keyed by thread, so a switch never carries a draft or scroll position into
 * another thread. The list holds the threads of every agent, those that need
 * the person first. Under it are the person's agents and the ones shared with
 * them: choosing one filters the list to its threads and is who a new chat is
 * with. They stand in groups of the person's own. A thread's report (/agent/{thread}/reports/{report})
 * takes the conversation's place. Work's queue, terminal, diff and review
 * stay in Work.
 */
export function AgentHome({ id, report, session, save, pollMs, streamStatus }: {
  id?: string;
  /** A report of thread id, shown in place of the conversation. */
  report?: string;
  session: ModeSession;
  save: () => void;
  pollMs: number;
  streamStatus: StreamStatus;
}): ReactNode {
  const navigate = useNavigate();
  const viewer = useViewer();
  const writable = canOperate(viewer.accountRole);
  // On a narrow screen the list is the page at /agent; a new chat is ?new=1.
  const narrow = useNarrowAgent();
  const search = useLocation().search;
  const inbox = narrow && !id && !new URLSearchParams(search).has("new");
  const [focusSignal, setFocusSignal] = useState(0);
  const { activeProjects, loading: projectsLoading } = useProject();
  // Agent and group changes are announced without a thread ID. A project that
  // is archived or restored changes what an agent's links say.
  const agentsChanged = useEventRefresh((event) => event.type === "thread.updated" && !event.thread_id);
  const agentsRead = useApi((signal) => listThreadAgents(signal), [agentsChanged, activeProjects.map((project) => project.id).join()], { pollMs: pollMs ? pollMs * 6 : 0 });
  const groupsRead = useApi((signal) => listThreadAgentGroups(signal), [agentsChanged], { pollMs: pollMs ? pollMs * 6 : 0 });
  const groups = groupsRead.data?.groups ?? [];
  // Which groups are closed, and the section of agents: this browser's, per
  // account; only their keys.
  const folded = useCollapsedGroups(userKey(demoScopedKey("platform.agentGroups"), viewer.user?.id));
  const agents = agentsRead.data?.agents ?? [];
  const builtin: BuiltinAgent = agentsRead.data?.builtin ?? { autonomy: DEFAULT_AUTONOMY, limits: {} };
  // The agent dialogs and the chat show the limits and pause an agent.
  const setAgentsRead = agentsRead.setData;
  const defaults = agentsRead.data?.limit_defaults;
  // Whether an agent's settings were opened for its limit on automatic turns.
  const [atTurns, setAtTurns] = useState(false);
  const controls = useMemo(() => ({
    defaults,
    atTurns,
    onPaused: (agent: string, on: boolean) => setAgentsRead((held) => {
      if (!held) return held;
      const paused = on || undefined;
      if (!agent) return { ...held, builtin: { ...held.builtin, paused } };
      return { ...held, agents: held.agents.map((one) => (one.id === agent ? { ...one, paused } : one)) };
    }),
  }), [defaults, atTurns, setAgentsRead]);
  const setAgents = (next: (held: ThreadAgent[]) => ThreadAgent[]) => setAgentsRead((held) => held && { ...held, agents: next(held.agents) });
  const [builtinOpen, setBuiltinOpen] = useState(false);
  const [chosen, setChosen] = useState(session.agentId);
  const agentId = chosenAgentId(chosen, agentsRead.data?.agents ?? null);
  const choose = useCallback((next: string) => {
    setChosen(next);
    if (session.agentId === next) return;
    session.agentId = next;
    save();
  }, [session, save]);
  useEffect(() => {
    if (agentId !== chosen) choose(agentId);
  }, [agentId, chosen, choose]);
  // The agent the list shows the threads of, "" for the built-in one.
  const [filter, setFilter] = useState<string | null>(null);
  const filterGone = Boolean(filter && agentsRead.data && !agents.some((agent) => agent.id === filter));
  useEffect(() => {
    if (filterGone) setFilter(null);
  }, [filterGone]);
  const [editing, setEditing] = useState<ThreadAgent | "new" | null>(null);
  const [startProject, setStartProject] = useState<string>();
  const edited = editing && editing !== "new" ? agents.find((agent) => agent.id === editing.id) : undefined;
  // Someone else's agent that went out of reach takes its dialog along.
  const lost = Boolean(editing && editing !== "new" && editing.owner && agentsRead.data && !edited);
  useEffect(() => {
    if (lost) setEditing(null);
  }, [lost]);
  // The button a dialog was opened with: whether it is still there decides
  // where the focus goes after saving.
  const opener = useRef<Element | null>(null);
  const openAgent = (target: ThreadAgent | "new", projectId?: string) => {
    opener.current = document.activeElement;
    setStartProject(projectId);
    setAtTurns(false);
    setEditing(target);
    // The delete question names how many threads go with it.
    if (target !== "new") agentsRead.refresh();
  };
  const openBuiltin = () => {
    setAtTurns(false);
    setBuiltinOpen(true);
  };
  /** From a chat whose agent reached its limit on automatic turns. */
  const changeTurns = (target: string) => {
    const agent = agents.find((known) => known.id === target);
    if (agent) openAgent(agent);
    else if (!target) openBuiltin();
    setAtTurns(true);
  };
  /** Proposes agents for a project: from the section of agents, a link in
   * Work and a project the built-in agent created. */
  const [settingUp, setSettingUp] = useState<string | null>(null);
  const setUpProjectAgents = (projectId: string) => {
    opener.current = document.activeElement;
    setSettingUp(projectId);
  };
  // From the section of agents, which is about no project: ask which one.
  const [choosingProject, setChoosingProject] = useState(false);
  const chooseSetUp = () => {
    if (activeProjects.length === 1) {
      setUpProjectAgents(activeProjects[0].id);
      return;
    }
    opener.current = document.activeElement;
    setChoosingProject(true);
  };
  // Work links here to set up a project's agents: open it once and drop the query.
  const setUpAsked = agentSetupProject(search);
  const canSetUp = writable && activeProjects.some((project) => project.id === setUpAsked);
  useEffect(() => {
    if (!setUpAsked || projectsLoading) return;
    if (canSetUp) setSettingUp(setUpAsked);
    navigate("/agent", { replace: true });
  }, [setUpAsked, projectsLoading, canSetUp, navigate]);
  const endSetUp = () => setSettingUp(null);
  const [editingGroup, setEditingGroup] = useState<ThreadAgentGroup | "new" | null>(null);
  const openGroup = (target: ThreadAgentGroup | "new") => {
    opener.current = document.activeElement;
    setEditingGroup(target);
  };
  // A deleted thread takes the focus along: the new chat starts at the page's
  // main part, from where the composer takes it when there is a keyboard.
  const [threadsGone, setThreadsGone] = useState(0);
  useEffect(() => {
    if (threadsGone && !id && document.activeElement === document.body) document.getElementById("main")?.focus({ preventScroll: true });
  }, [threadsGone, id]);
  const [deletingGroup, setDeletingGroup] = useState<ThreadAgentGroup | null>(null);
  const [justSaved, setJustSaved] = useState<SavedInDialog | null>(null);
  // A deleted group takes its menu along: focus goes to New group.
  const newGroup = useRef<HTMLButtonElement>(null);
  const [groupGone, setGroupGone] = useState(0);
  useEffect(() => {
    if (groupGone) newGroup.current?.focus();
  }, [groupGone]);
  const moveGroup = async (group: ThreadAgentGroup, position: number) => {
    try {
      await updateThreadAgentGroup(group.id, { position });
    } catch (failure) {
      toast.error(errorMessage(failure));
      return false;
    }
    const rest = groups.filter((other) => other.id !== group.id);
    groupsRead.setData({ groups: [...rest.slice(0, position), group, ...rest.slice(position)] });
    return true;
  };
  // The thread this page was opened on from the inbox: going back is then the
  // browser's Back, and the inbox is where the person left it.
  const fromInbox = useRef<string | null>(null);
  const lastOpen = useRef<string | null>(null);
  useEffect(() => {
    if (fromInbox.current && (id !== fromInbox.current || report)) fromInbox.current = null;
  }, [id, report]);
  const toInbox = useCallback(() => {
    if (fromInbox.current) window.history.back();
    else navigate("/agent");
  }, [navigate]);
  // Focus returns to the row of the thread the person was in; nothing scrolls.
  useEffect(() => {
    if (!inbox) {
      if (id) lastOpen.current = id;
      return;
    }
    const last = lastOpen.current;
    if (!last) return;
    lastOpen.current = null;
    // The row can be folded away by now: the page then takes it.
    const row = document.querySelector<HTMLElement>(`.agent-chat__side [data-thread="${CSS.escape(last)}"] a`);
    (row ?? document.getElementById("main"))?.focus({ preventScroll: true });
  }, [inbox, id]);
  // The open thread stays: a new chat is one press away.
  const filterTo = (next: string | null) => {
    setFilter(next);
    if (next !== null) choose(next);
  };
  const newChat = useCallback(() => {
    // While the list shows one agent, a new chat is with that one.
    if (filter !== null) choose(filter);
    if (narrow) navigate("/agent?new=1");
    else if (id) navigate("/agent");
    setFocusSignal((value) => value + 1);
  }, [id, narrow, navigate, filter, choose]);
  useKeyboard([{ keys: "n", handler: newChat }], writable);
  // A thread opened from the list or from a notification goes to what waits in it, once.
  const [arrival, setArrival] = useState<{ id: string; signal: number } | null>(null);
  const arrive = useCallback((target: string) => {
    setArrival((last) => ({ id: target, signal: (last?.signal ?? 0) + 1 }));
  }, []);
  const openThread = (thread: AgentThread) => {
    if (inbox) fromInbox.current = thread.id;
    setFocusSignal(0);
    arrive(thread.id);
  };
  useEffect(() => {
    setArrival((last) => (last && last.id !== id ? null : last));
  }, [id]);
  const notified = new URLSearchParams(search).has("waiting");
  useEffect(() => {
    if (!id || !notified) return;
    setFocusSignal(0);
    arrive(id);
    navigate(threadHref(id), { replace: true });
  }, [id, notified, arrive, navigate]);
  const agentsOpen = !folded.collapsed.has(AGENTS_SECTION);
  const list = (
    <ThreadList currentId={id} writable={writable} pollMs={pollMs} onNewChat={newChat} onOpen={openThread} agents={agents} agentId={agentId} filter={filter} onFilter={filterTo} deleted={threadsGone}>
      {(counts, select) => (
        <AgentList
          error={agentsRead.error}
          open={agentsOpen}
          onToggle={() => folded.toggle(AGENTS_SECTION)}
          filter={filter}
          needs={(agent) => needsOf([agent], counts)}
          total={needsOf(["", ...agents.map((agent) => agent.id)], counts)}
          only={Boolean(agentsRead.data) && !agents.length}
          writable={writable}
          onSelect={select}
          onNew={() => openAgent("new")}
          onEdit={openAgent}
          onEditBuiltin={openBuiltin}
          builtinPaused={builtin.paused}
          actions={
            <>
              <button
                type="button"
                ref={newGroup}
                className="agent-threads__toggle"
                aria-haspopup="dialog"
                onClick={() => openGroup("new")}
              >
                {t("agentGroups.new")}
              </button>
              {activeProjects.length ? (
                <button type="button" className="agent-threads__toggle" aria-haspopup="dialog" onClick={chooseSetUp}>
                  {t("threadAgents.setUp")}
                </button>
              ) : null}
            </>
          }
        >
          {(row) => (
            <>
              {groupsRead.error ? <p role="alert" className="agent-threads__status"><ErrorText error={groupsRead.error} /></p> : null}
              {agentsRead.data && (groupsRead.data || groupsRead.error) ? (
                <AgentGroups
                  agents={agents}
                  groups={groups}
                  filter={filter}
                  needs={(ids) => needsOf(ids, counts)}
                  writable={writable}
                  saved={justSaved}
                  folded={folded}
                  row={row}
                  onEditGroup={openGroup}
                  onDeleteGroup={setDeletingGroup}
                  onMoveGroup={moveGroup}
                />
              ) : null}
              <LostAgentNotes lost={agentsRead.data?.lost_notes} writable={writable} />
            </>
          )}
        </AgentList>
      )}
    </ThreadList>
  );
  // Replies can repeat text someone else wrote (Work sources, files): no
  // image in Agent mode loads on its own.
  return (
    <MarkdownImagesContext.Provider value="link">
    <MarkdownCodeTextContext.Provider value={true}>
    <AgentControlsContext.Provider value={controls}>
    <main id="main" tabIndex={-1} className="main-content agent-chat" data-open={inbox ? undefined : "true"}>
      <aside className="agent-chat__side theme-dark" aria-label={t("agentHome.threads")}>
        {list}
        {!viewer.user ? <p className="agent-chat__shared">{t("agentHome.shared")}</p> : null}
      </aside>
      {inbox ? null : id && report ? (
        <ReportPane
          key={`${id}/${report}`}
          threadId={id}
          reportId={report}
          writable={writable}
          admin={isAdmin(viewer.accountRole)}
          pollMs={pollMs}
          streamStatus={streamStatus}
          onBack={toInbox}
          agents={agents}
          onAgent={choose}
        />
      ) : (
        <ChatPane
          // A new chat starts over with another agent, and once its projects
          // are known or change: it starts with those attached.
          key={id ?? `:${agentId}:${agents.find((agent) => agent.id === agentId)?.projects.map((project) => project.id).join() ?? "?"}`}
          id={id}
          session={session}
          save={save}
          pollMs={pollMs}
          streamStatus={streamStatus}
          writable={writable}
          admin={isAdmin(viewer.accountRole)}
          canResume={writable && !viewer.limited}
          onBack={toInbox}
          focusSignal={focusSignal}
          arrival={arrival && arrival.id === id ? arrival.signal : 0}
          agents={agents}
          agentId={agentId}
          builtin={builtin}
          onAgent={choose}
          onSetUpProject={setUpProjectAgents}
          onViewAgent={openAgent}
          onChangeTurns={changeTurns}
          onDeleted={() => setThreadsGone((value) => value + 1)}
          notice={writable ? (
            <LinksNotice
              agents={agents}
              onEdit={openAgent}
              onDismissed={() => setAgents((held) => held.map((agent) => ({ ...agent, links_notice: undefined })))}
            />
          ) : null}
        />
      )}
      {edited?.owner ? (
        <SharedAgentDialog
          key={edited.id}
          agent={edited}
          writable={writable}
          onClose={() => setEditing(null)}
          onSaved={(saved) => setAgents((held) => held.map((agent) => (agent.id === saved.id ? saved : agent)))}
          onStale={agentsRead.refresh}
        />
      ) : editing && !lost ? (
        <AgentDialog
          key={editing === "new" ? "" : editing.id}
          projectId={startProject}
          agent={editing === "new" ? undefined : edited ?? editing}
          writable={writable}
          onClose={() => setEditing(null)}
          onSaved={(saved, created) => {
            setEditing(null);
            setAgents((held) => (created ? withNewAgent(held, saved) : held.map((agent) => (agent.id === saved.id ? saved : agent))));
            if (!created) {
              setJustSaved({ agent: saved.id, opener: opener.current });
              return;
            }
            setFilter(null);
            choose(saved.id);
            if (narrow) navigate("/agent?new=1");
            else if (id) navigate("/agent");
            setFocusSignal((value) => value + 1);
          }}
          onDeleted={(gone) => {
            setEditing(null);
            setAgents((held) => held.filter((agent) => agent.id !== gone));
            if (gone !== agentId) return;
            choose("");
            if (id) navigate("/agent");
          }}
        />
      ) : null}
      {settingUp ? (
        <AgentSetupDialog
          key={settingUp}
          projectId={settingUp}
          project={activeProjects.find((project) => project.id === settingUp)?.name}
          admin={isAdmin(viewer.accountRole)}
          live={streamStatus === "open"}
          pollMs={pollMs}
          onClose={endSetUp}
          onManual={() => {
            // Closed first: the form then gives the focus back to where this one began.
            flushSync(() => setSettingUp(null));
            if (opener.current instanceof HTMLElement) opener.current.focus();
            openAgent("new", settingUp);
          }}
          onCreated={(made, done) => {
            setAgents((held) => made.filter((agent) => !held.some((known) => known.id === agent.id)).reduce(withNewAgent, held));
            if (!done) return;
            endSetUp();
            // A closed section would keep them out of sight.
            for (const key of [AGENTS_SECTION, "other"]) if (folded.collapsed.has(key)) folded.toggle(key);
            setJustSaved({ agent: made[0]?.id, opener: opener.current });
            toast.success(t("agentSetup.done", { count: made.length }));
          }}
        />
      ) : null}
      {choosingProject ? (
        <ChooseSetupProject
          projects={activeProjects}
          onClose={() => setChoosingProject(false)}
          onChosen={(projectId) => {
            setChoosingProject(false);
            setSettingUp(projectId);
          }}
        />
      ) : null}
      {editingGroup ? (
        <AgentGroupDialog
          group={editingGroup === "new" ? undefined : editingGroup}
          groups={groups}
          agents={agents}
          onClose={() => setEditingGroup(null)}
          onSaved={(saved) => {
            setEditingGroup(null);
            groupsRead.setData({ groups: groupsWith(groups, saved) });
            setJustSaved({ group: saved.id, opener: opener.current });
          }}
        />
      ) : null}
      {deletingGroup ? (
        <DeleteAgentGroup
          group={deletingGroup}
          onClose={() => setDeletingGroup(null)}
          onDeleted={() => {
            setDeletingGroup(null);
            groupsRead.setData({ groups: groups.filter((group) => group.id !== deletingGroup.id) });
            setGroupGone((value) => value + 1);
          }}
        />
      ) : null}
      {builtinOpen && agentsRead.data ? (
        <BuiltinAgentDialog
          builtin={builtin}
          onClose={() => setBuiltinOpen(false)}
          onSaved={(saved) => {
            setBuiltinOpen(false);
            setAgentsRead((held) => held && { ...held, builtin: saved });
          }}
        />
      ) : null}
    </main>
    </AgentControlsContext.Provider>
    </MarkdownCodeTextContext.Provider>
    </MarkdownImagesContext.Provider>
  );
}
