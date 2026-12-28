import { createContext, useContext, useEffect, useId, useMemo, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import { Switch } from "@astryxdesign/core/Switch";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { Dialog } from "../../components/Dialog";
import { Icon } from "../../components/Icon";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { byteLength } from "../../lib/agentChat";
import {
  BUILTIN_AGENT, createMemory, deleteAgentNote, deleteAgentNotes, errorMessage, getAgentNotes, switchAgentNotes, updateAgentNote,
  type AgentNote, type AgentNotes, type AgentThreadView, type LostNotes, type NotesUsed, type ThreadAgent,
} from "../../lib/api";
import { formatDate, formatNumber } from "../../lib/format";
import { threadHref } from "../../lib/modes";
import { useProject } from "../../lib/project";
import { Link } from "../../lib/router";
import { agentProjects, linkedProjects, type LinkedProjects } from "../../lib/threadAgents";

/*
 * What an agent remembers for this person between threads: the list, where
 * they read, change and delete every note and switch notes off, and the ways
 * to it. The server decides what a turn is sent and who sees which note
 * (internal/orchestrator/thread_notes.go). Work's memories are another thing:
 * a note gets there only as a copy the person makes here.
 */

/** Whose notes a view is about. */
export interface NotesOf {
  /** "" is the built-in Agent. */
  id: string;
  /** "" when it is not known: of an agent out of reach. */
  name: string;
  /** The projects a note can be about. */
  linked: LinkedProjects;
}

/** The project a note is about, and in words when it is not used for now. */
export function NoteProject({ note }: { note: Pick<AgentNote, "project"> }): ReactNode {
  const { project } = note;
  if (!project) return null;
  const why = () => {
    switch (project.access) {
      case "archived":
        return t("agentNotes.unused.archived");
      case "missing":
        return t("agentNotes.unused.missing");
      case "not_linked":
        return t("agentNotes.unused.notLinked");
      default:
        return t("agentNotes.unused.noAccess");
    }
  };
  return (
    <span className="agent-notes__project">
      <Icon name="folder" size={12} />
      <span>{[project.name, project.access === "ok" ? "" : why()].filter(Boolean).join(" · ")}</span>
    </span>
  );
}

/** One note while it is changed. */
function NoteForm({ agent, note, maxBytes, onSaved, onCancel }: {
  agent: NotesOf;
  note: AgentNote;
  maxBytes: number;
  onSaved: (note: AgentNote) => void;
  onCancel: () => void;
}): ReactNode {
  const { activeProjects } = useProject();
  const [text, setText] = useState(note.text);
  const [project, setProject] = useState(note.project?.id ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const tooLong = byteLength(text.trim()) > maxBytes;
  const options = [
    { value: "", label: t("agentNotes.project.none") },
    ...agentProjects(activeProjects, agent.linked).map(({ id, name }) => ({ value: id, label: name })),
  ];
  // One that is out of reach can stay, or go.
  if (note.project && !options.some(({ value }) => value === note.project?.id)) {
    options.push({ value: note.project.id, label: note.project.name ?? t("agentNotes.project.unknown") });
  }
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy || tooLong || !text.trim()) return;
    setBusy(true);
    setError(null);
    try {
      onSaved(await updateAgentNote(agent.id || BUILTIN_AGENT, note.id, {
        text: text.trim(), ...(project === (note.project?.id ?? "") ? {} : { project_id: project }),
      }));
    } catch (failure) {
      setError(errorMessage(failure));
      setBusy(false);
    }
  };
  // Escape leaves the note, not the whole list; in the open choice of projects it closes that.
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key !== "Escape" || event.nativeEvent.isComposing || !(event.target instanceof HTMLTextAreaElement)) return;
    event.preventDefault();
    event.stopPropagation();
    if (!busy) onCancel();
  };
  return (
    <form onSubmit={(event) => void submit(event)} onKeyDown={onKeyDown} noValidate>
      <VStack gap={3}>
        <TextArea
          label={t("agentNotes.text")}
          rows={3}
          hasAutoFocus
          value={text}
          onChange={setText}
          isDisabled={busy}
          status={tooLong ? { type: "error", message: t("agentNotes.tooLong", { max: formatNumber(maxBytes) }) } : undefined}
        />
        <Selector
          label={t("agentNotes.project")}
          description={t("agentNotes.project.hint")}
          value={project}
          onChange={setProject}
          options={options}
          isDisabled={busy}
        />
        {error ? <Banner status="error" title={error} /> : null}
        <div className="agent-notes__buttons">
          <Button label={busy ? t("common.saving") : t("common.save")} size="sm" variant="primary" type="submit" isDisabled={busy || tooLong || !text.trim()} />
          <Button label={t("common.cancel")} size="sm" variant="ghost" isDisabled={busy} onClick={onCancel} />
        </div>
      </VStack>
    </form>
  );
}

/** Copies a note to a project's memories, as the person reads and changes it first. */
function CopyToMemory({ note, onClose }: { note: AgentNote; onClose: () => void }): ReactNode {
  const formId = useId();
  const { activeProjects } = useProject();
  const [text, setText] = useState(note.text);
  const [project, setProject] = useState(activeProjects.some(({ id }) => id === note.project?.id) ? note.project?.id ?? "" : "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy || !project || !text.trim()) return;
    setBusy(true);
    setError(null);
    try {
      await createMemory({
        content: text.trim(), category: "project", importance: 3, pinned: false, tags: [], when_to_use: "", scope: "global", source: "user",
      }, project);
      toast.success(t("agentNotes.copy.done", { project: activeProjects.find(({ id }) => id === project)?.name ?? "" }));
      onClose();
    } catch (failure) {
      setError(errorMessage(failure));
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("agentNotes.copy")}
      description={t("agentNotes.copy.description")}
      width={520}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button label={busy ? t("common.saving") : t("agentNotes.copy.confirm")} variant="primary" type="submit" form={formId} isDisabled={busy || !project || !text.trim()} />
        </>
      }
    >
      <form id={formId} onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={4}>
          <TextArea label={t("agentNotes.copy.text")} rows={4} hasAutoFocus value={text} onChange={setText} isDisabled={busy} />
          <Selector
            label={t("agentNotes.project")}
            description={t("agentNotes.copy.project.hint")}
            placeholder={t("agentNotes.copy.project.placeholder")}
            value={project}
            onChange={setProject}
            options={activeProjects.map(({ id, name }) => ({ value: id, label: name }))}
            isDisabled={busy}
          />
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </form>
    </Dialog>
  );
}

/** Every note of the person with one agent. */
export function NotesDialog({ agent, writable, onClose, onLeave = onClose }: {
  agent: NotesOf;
  writable: boolean;
  onClose: () => void;
  /** Opens a thread instead: also closes the dialog this one was opened from. */
  onLeave?: () => void;
}): ReactNode {
  const headId = useId();
  const key = agent.id || BUILTIN_AGENT;
  const changed = useEventRefresh((event) => event.type === "thread.updated" && !event.thread_id);
  const { data, error, refresh, setData } = useApi((signal) => getAgentNotes(key, signal), [key, changed]);
  const [editing, setEditing] = useState("");
  const [copying, setCopying] = useState<AgentNote | null>(null);
  const [deleting, setDeleting] = useState<AgentNote | "all" | null>(null);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const head = useRef<HTMLHeadingElement>(null);
  const rows = useRef(new Map<string, HTMLLIElement>());
  /** The note, or "" for the heading, that takes the focus once the button that had it is gone. */
  const [focus, setFocus] = useState<string | null>(null);
  useEffect(() => {
    if (focus === null) return;
    (rows.current.get(focus) ?? head.current)?.focus();
    setFocus(null);
  }, [focus]);

  const set = (next: (held: AgentNotes) => AgentNotes) => setData((held) => held && next(held));
  const toggle = async (on: boolean) => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    try {
      setData(await switchAgentNotes(key, on));
    } catch (failure) {
      setProblem(errorMessage(failure));
    }
    setBusy(false);
  };
  const remove = async () => {
    if (!deleting) return;
    setBusy(true);
    setProblem(null);
    try {
      if (deleting === "all") await deleteAgentNotes(key);
      else await deleteAgentNote(key, deleting.id);
      set((held) => ({ ...held, notes: deleting === "all" ? [] : held.notes.filter((note) => note.id !== deleting.id) }));
      setDeleting(null);
      setFocus("");
    } catch (failure) {
      setProblem(errorMessage(failure));
      refresh();
    }
    setBusy(false);
  };
  const stopEditing = (id: string) => {
    setEditing("");
    setFocus(id);
  };

  const off = data?.agent_off;
  const notes = data?.notes ?? [];
  return (
    <>
      <Dialog
        open
        onClose={onClose}
        title={agent.name ? t("agentNotes.dialog.title", { name: agent.name }) : t("agentNotes.open")}
        description={t("agentNotes.dialog.description")}
        footer={<Button label={t("common.close")} variant="ghost" onClick={onClose} />}
      >
        <VStack gap={5}>
          {error ? <Banner status="error" title={errorMessage(error)} endContent={<Button label={t("common.retry")} size="sm" variant="secondary" onClick={refresh} />} /> : null}
          {problem && !deleting ? <Banner status="error" title={problem} /> : null}
          {data && off ? (
            <Banner status="info" title={t("agentNotes.off")} />
          ) : data ? (
            <Switch
              label={t("agentNotes.switch")}
              description={data.on ? t("agentNotes.switch.on") : t("agentNotes.switch.off")}
              value={data.on}
              onChange={(on) => void toggle(on)}
              isDisabled={busy || !writable}
              width="100%"
            />
          ) : null}
          {data ? (
            <section aria-labelledby={headId}>
              <div className="agent-notes__head">
                <h3 className="agent-agents__label" id={headId} ref={head} tabIndex={-1}>
                  {t("agentNotes.count", { count: notes.length, number: formatNumber(notes.length), limit: formatNumber(data.limit) })}
                </h3>
                {writable && notes.length ? (
                  <Button label={t("agentNotes.deleteAll")} size="sm" variant="ghost" aria-haspopup="dialog" onClick={() => setDeleting("all")} />
                ) : null}
              </div>
              {notes.length ? (
                <ul className="agent-notes__list" aria-labelledby={headId}>
                  {notes.map((note) => (
                    <li
                      key={note.id}
                      className="agent-notes__note"
                      tabIndex={-1}
                      ref={(node) => {
                        if (node) rows.current.set(note.id, node);
                        else rows.current.delete(note.id);
                      }}
                    >
                      {editing === note.id ? (
                        <NoteForm
                          agent={agent}
                          note={note}
                          maxBytes={data.max_bytes}
                          onSaved={(saved) => {
                            set((held) => ({ ...held, notes: held.notes.map((other) => (other.id === saved.id ? saved : other)) }));
                            stopEditing(note.id);
                          }}
                          onCancel={() => stopEditing(note.id)}
                        />
                      ) : (
                        <>
                          <p className="agent-notes__text">{note.text}</p>
                          <div className="agent-notes__foot">
                            <span className="agent-notes__meta">
                              <NoteProject note={note} />
                              <time dateTime={note.created_at}>{formatDate(note.created_at, { dateStyle: "medium" })}</time>
                              {note.thread_id ? <Link to={threadHref(note.thread_id)} onClick={onLeave}>{t("agentNotes.thread")}</Link> : null}
                            </span>
                            {writable ? (
                              <span className="agent-notes__tools">
                                {off ? null : (
                                  <IconButton label={t("agentNotes.edit")} tooltip={t("agentNotes.edit")} size="sm" variant="ghost" icon={<Icon name="edit" size={13} />} onClick={() => setEditing(note.id)} />
                                )}
                                <IconButton label={t("agentNotes.copy")} tooltip={t("agentNotes.copy")} size="sm" variant="ghost" icon={<Icon name="library" size={13} />} aria-haspopup="dialog" onClick={() => setCopying(note)} />
                                <IconButton label={t("agentNotes.delete")} tooltip={t("agentNotes.delete")} size="sm" variant="ghost" icon={<Icon name="trash" size={13} />} aria-haspopup="dialog" onClick={() => setDeleting(note)} />
                              </span>
                            ) : null}
                          </div>
                        </>
                      )}
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="agent-agents__hint">{data.on && !off ? t("agentNotes.empty") : t("agentNotes.empty.off")}</p>
              )}
            </section>
          ) : error ? null : <p className="agent-agents__hint">{t("common.loading")}</p>}
        </VStack>
      </Dialog>
      {copying ? <CopyToMemory note={copying} onClose={() => setCopying(null)} /> : null}
      <ConfirmDialog
        open={deleting !== null}
        title={deleting === "all" ? t("agentNotes.deleteAll.title") : t("agentNotes.delete.title")}
        description={deleting === "all" ? t("agentNotes.deleteAll.text", { count: notes.length }) : t("agentNotes.delete.text")}
        confirmLabel={deleting === "all" ? t("agentNotes.deleteAll") : t("agentNotes.delete")}
        tone="danger"
        busy={busy}
        error={problem}
        onConfirm={() => void remove()}
        onClose={() => {
          setDeleting(null);
          setProblem(null);
        }}
      >
        {deleting && deleting !== "all" ? <p className="agent-notes__text agent-notes__quote">{deleting.text}</p> : null}
      </ConfirmDialog>
    </>
  );
}

/** The way to the notes from an agent's own settings. */
export function AgentNotesField({ agent, writable, onLeave }: { agent: NotesOf; writable: boolean; onLeave: () => void }): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <>
      <div className="agent-agents__links agent-notes__field">
        <h3 className="agent-agents__label">{t("agentNotes.title")}</h3>
        <p className="agent-agents__hint">{t("agentNotes.field.hint")}</p>
        <div>
          <Button label={t("agentNotes.open")} size="sm" variant="secondary" aria-haspopup="dialog" onClick={() => setOpen(true)} />
        </div>
      </div>
      {open ? <NotesDialog agent={agent} writable={writable} onClose={() => setOpen(false)} onLeave={onLeave} /> : null}
    </>
  );
}

/** Notes with agents the person cannot use now: found here once no thread leads to them. */
export function LostAgentNotes({ lost, writable }: { lost: readonly LostNotes[] | undefined; writable: boolean }): ReactNode {
  const titleId = useId();
  const [open, setOpen] = useState<LostNotes | null>(null);
  // The open one stays while its last note goes.
  if (!lost?.length && !open) return null;
  return (
    <section className="agent-notes__lost" aria-labelledby={titleId}>
      <h2 className="section__title" id={titleId}>{t("agentNotes.lost.title")}</h2>
      <ul className="agent-threads__list">
        {lost?.map((notes) => (
          <li key={notes.agent_id}>
            <button type="button" className="agent-agents__pick" aria-haspopup="dialog" onClick={() => setOpen(notes)}>
              <span className="agent-threads__name">{notes.agent_name || t("agentNotes.lost.unnamed")}</span>
              <span className="agent-agents__scope">{t("agentNotes.lost.count", { count: notes.notes })}</span>
            </button>
          </li>
        ))}
      </ul>
      {open ? <NotesDialog agent={{ id: open.agent_id, name: open.agent_name ?? "", linked: [] }} writable={writable} onClose={() => setOpen(null)} /> : null}
    </section>
  );
}

// --- in a thread -----------------------------------------------------------------------

interface ThreadNotes {
  /** The agent as a path names it. */
  agent: string;
  writable: boolean;
  open: () => void;
}

const ThreadNotesContext = createContext<ThreadNotes | null>(null);

/** The notes a thread's replies save and use; null outside one. */
export const useThreadNotes = () => useContext(ThreadNotesContext);

/** Gives a thread's replies the way to the notes with its agent. */
export function ThreadNotesProvider({ thread, agents, writable, children }: {
  thread: AgentThreadView | null;
  agents: readonly ThreadAgent[];
  /** The person can change what is theirs; also in a thread that is read-only. */
  writable: boolean;
  children: ReactNode;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const id = thread?.agent_id ?? "";
  const value = useMemo(() => (thread ? { agent: id || BUILTIN_AGENT, writable, open: () => setOpen(true) } : null), [Boolean(thread), id, writable]);
  const name = id ? agents.find((agent) => agent.id === id)?.name ?? thread?.agent_name ?? "" : t("threadAgents.general");
  return (
    <ThreadNotesContext.Provider value={value}>
      {children}
      {open && thread ? <NotesDialog agent={{ id, name, linked: linkedProjects(id, agents) }} writable={writable} onClose={() => setOpen(false)} /> : null}
    </ThreadNotesContext.Provider>
  );
}

/** How many notes in words, and how many did not fit. */
export function notesUsedText({ used, left_out: left = 0 }: NotesUsed): string {
  const text = t("agentNotes.used", { count: used, number: formatNumber(used) });
  return left ? `${text} · ${t("agentNotes.used.leftOut", { count: left, number: formatNumber(left) })}` : text;
}

/** Under a reply: which notes went along with the question. */
export function UsedNotes({ notes }: { notes?: NotesUsed }): ReactNode {
  const thread = useThreadNotes();
  if (!notes) return null;
  return (
    <p className="agent-notes__used">
      <Icon name="pin" size={12} />
      <span>{notesUsedText(notes)}</span>
      {thread ? <button type="button" className="agent-notes__link" aria-haspopup="dialog" onClick={thread.open}>{t("agentNotes.open")}</button> : null}
    </p>
  );
}
