import type { AgentAction, AgentNote, AgentNotes, AgentOff, LostNotes, NotesUsed } from "./api";
import type { MockMethod, MockResponse } from "./mock";

/*
 * Notes in the demo, as internal/orchestrator/thread_notes.go and
 * thread_note_actions.go keep them: what an agent remembers for one person
 * between threads. mockThreads.ts decides who can use which agent.
 */

const LIMIT = 100;
const MAX_BYTES = 1 << 10;
/** What one question takes along. */
const TURN_BYTES = 8 << 10;

const bytes = (value: string) => new TextEncoder().encode(value).length;

/** One thing a demo reply does: save this note. */
export interface MockNoteAction {
  name: "save_note";
  input: { text: string };
  /** It is about the project the agent acts in. */
  about?: true;
}

type ProjectRef = NonNullable<AgentNote["project"]>;

/** A note as stored; action is the change that saved it. */
export interface StoredNote {
  id: string;
  /** The agent's ID, "" for the built-in one. */
  agent: string;
  text: string;
  project: string;
  thread: string;
  action?: string;
  created_at: string;
  updated_at: string;
}

/** The agent of a request, as it is for this person. */
export interface NotesAgent {
  id: string;
  off?: AgentOff;
  /** Whether it is linked to the project; the built-in Agent is to every one. */
  linked(project: string): boolean;
}

export function createAgentNotesMock(deps: {
  makeId(prefix: string): string;
  nowIso(): string;
  /** The person's list changed. */
  changed(): void;
  fail(status: number, code: string, message: string): MockResponse;
  /** A project as the person may see it now. */
  project(id: string): ProjectRef;
  /** The notes a person starts with (demo content). */
  seed?(owner: string): StoredNote[];
}) {
  const notesOf = new Map<string, StoredNote[]>();
  const offFor = new Map<string, Set<string>>();
  const ok = (body: unknown): MockResponse => ({ status: 200, body: structuredClone(body) });
  const missing = () => deps.fail(404, "not_found", "Note not found.");
  const conflict = (message: string) => deps.fail(409, "illegal_transition", message);

  function all(owner: string): StoredNote[] {
    let notes = notesOf.get(owner);
    if (!notes) {
      notes = deps.seed?.(owner) ?? [];
      notesOf.set(owner, notes);
    }
    return notes;
  }
  const of = (owner: string, agent: string) =>
    all(owner).filter((note) => note.agent === agent).sort((a, b) => b.created_at.localeCompare(a.created_at));
  const isOn = (owner: string, agent: string) => !offFor.get(owner)?.has(agent);

  function remove(owner: string, gone: (note: StoredNote) => boolean): number {
    const kept = all(owner).filter((note) => !gone(note));
    const count = all(owner).length - kept.length;
    notesOf.set(owner, kept);
    return count;
  }

  function view(note: StoredNote, linked: (project: string) => boolean = () => true): AgentNote {
    const { id, text, project, thread, created_at, updated_at } = note;
    const ref = project ? deps.project(project) : undefined;
    return {
      id, text, created_at, updated_at,
      ...(thread ? { thread_id: thread } : {}),
      ...(ref ? { project: ref.access === "ok" && !linked(project) ? { ...ref, access: "not_linked" as const } : ref } : {}),
    };
  }

  const clean = (text: unknown) => (typeof text === "string" ? text.trim() : "");
  function refuseText(text: string): MockResponse | null {
    if (!text) return deps.fail(400, "invalid_input", "a note needs text");
    return bytes(text) > MAX_BYTES ? deps.fail(400, "invalid_input", `a note holds at most ${MAX_BYTES} bytes, and this is ${bytes(text)}: make it shorter`) : null;
  }

  return {
    /** Everything under /api/thread-agents/{agent}/notes. */
    route(owner: string, method: MockMethod, agent: NotesAgent, id: string | undefined, input: Record<string, unknown>): MockResponse {
      const notes = of(owner, agent.id);
      const list = (): MockResponse => {
        const body: AgentNotes = {
          on: isOn(owner, agent.id), ...(agent.off ? { agent_off: agent.off } : {}), limit: LIMIT, max_bytes: MAX_BYTES,
          notes: of(owner, agent.id).map((note) => view(note, agent.off ? undefined : agent.linked)),
        };
        return ok(body);
      };
      if (method === "GET" && !id) return list();
      if (method === "DELETE") {
        if (id && !notes.some((note) => note.id === id)) return missing();
        const deleted = remove(owner, (note) => note.agent === agent.id && (!id || note.id === id));
        deps.changed();
        return ok(id ? { id, deleted: true } : { deleted });
      }
      if (method !== "PATCH") return missing();
      if (agent.off) return deps.fail(403, "agent_unavailable", "This agent is not available to you.");
      if (!id) {
        if (typeof input.on !== "boolean") return deps.fail(400, "invalid_input", "specify on");
        const off = offFor.get(owner) ?? new Set();
        offFor.set(owner, off);
        if (input.on) off.delete(agent.id);
        else off.add(agent.id);
        deps.changed();
        return list();
      }
      const note = notes.find((candidate) => candidate.id === id);
      if (!note) return missing();
      if (input.text === undefined && input.project_id === undefined) return deps.fail(400, "invalid_input", "specify text or project_id");
      const text = input.text === undefined ? note.text : clean(input.text);
      const project = input.project_id === undefined ? note.project : clean(input.project_id);
      const bad = refuseText(text);
      if (bad) return bad;
      if (project && project !== note.project && (deps.project(project).access !== "ok" || !agent.linked(project))) {
        return deps.fail(400, "invalid_input", "the agent is not linked to that project, so it would never use the note");
      }
      if (notes.some((other) => other !== note && other.text === text && other.project === project)) return conflict("there is a note with this text already");
      if (text !== note.text || project !== note.project) {
        Object.assign(note, { text, project, updated_at: deps.nowIso() });
        deps.changed();
      }
      return ok(view(note, agent.linked));
    },

    /** Saves what an agent asked to keep: the refusal when it cannot. */
    save(owner: string, agent: string, thread: string, action: AgentAction): MockResponse | null {
      const text = clean(action.input.text);
      const project = clean(action.input.project_id);
      const notes = of(owner, agent);
      const bad = refuseText(text);
      if (bad) return bad;
      if (!isOn(owner, agent)) return conflict("notes are switched off for this agent, so nothing was saved: the person can switch them on in the agent's list of notes");
      if (notes.some((note) => note.text === text && note.project === project)) return conflict("there is a note with this text already");
      if (notes.length >= LIMIT) return conflict(`this agent holds ${LIMIT} notes for the person, the most there can be: they can delete some in its list of notes`);
      const now = deps.nowIso();
      all(owner).push({ id: deps.makeId("note"), agent, text, project, thread, action: action.id, created_at: now, updated_at: now });
      return null;
    },

    /** The note an action saved, as it is now. */
    saved(owner: string, action: string): AgentNote | undefined {
      const note = all(owner).find((candidate) => candidate.action === action);
      return note && view(note);
    },

    /** How many notes a question takes along. The newest first is close enough here. */
    used(owner: string, agent: NotesAgent): NotesUsed | undefined {
      if (agent.off || !isOn(owner, agent.id)) return undefined;
      const usable = of(owner, agent.id).filter(({ project }) => !project || (deps.project(project).access === "ok" && agent.linked(project)));
      let room = TURN_BYTES;
      const used = usable.filter(({ text }) => (room -= bytes(text)) >= 0).length;
      if (!used) return undefined;
      return { used, ...(usable.length > used ? { left_out: usable.length - used } : {}) };
    },

    /** How many notes made in the thread there still are. */
    made: (owner: string, thread: string) => all(owner).filter((note) => note.thread === thread).length,

    /** The agents these notes are with that the person cannot use now. */
    lost(owner: string, off: (agent: string) => AgentOff | undefined, name: (agent: string) => string | undefined): LostNotes[] {
      return [...new Set(all(owner).map((note) => note.agent))].flatMap((agent) => {
        const agentOff = agent ? off(agent) : undefined;
        const called = name(agent);
        return agentOff ? [{ agent_id: agent, ...(called ? { agent_name: called } : {}), agent_off: agentOff, notes: of(owner, agent).length }] : [];
      });
    },

    has: (owner: string, agent: string) => all(owner).some((note) => note.agent === agent),

    /** A thread is deleted, with the notes made in it or without. */
    dropThread(owner: string, thread: string, withNotes: boolean) {
      if (withNotes) remove(owner, (note) => note.thread === thread);
      for (const note of all(owner)) {
        if (note.thread !== thread) continue;
        note.thread = "";
        delete note.action;
      }
    },

    /** An agent is deleted, and everyone's notes with it. */
    dropAgent(agent: string) {
      for (const owner of notesOf.keys()) remove(owner, (note) => note.agent === agent);
      for (const off of offFor.values()) off.delete(agent);
    },

    dropOwner(owner: string) {
      notesOf.set(owner, []);
      offFor.delete(owner);
    },
  };
}

const HOUR = 60 * 60 * 1000;

/**
 * The notes the demo starts with: some with the built-in Agent, one of them
 * about a project that is gone. In the accounts preview Ada also has some
 * with an agent that is not shared with her any more.
 */
export function seedMockNotes(places: { project: string; agent: string; lostAgent?: string }): StoredNote[] {
  const note = (index: number, agent: string, text: string, hoursAgo: number, project = "", thread = ""): StoredNote => {
    const at = new Date(Date.now() - hoursAgo * HOUR).toISOString();
    return { id: `note_demo_${index}`, agent, text, project, thread, created_at: at, updated_at: at };
  };
  return [
    note(1, "", "Reports open with the decision that is needed; the figures come after it.", 26, "", "thr_demo_report"),
    note(2, "", "Atlas ships on Thursdays, never on a Friday.", 70, places.project, "thr_demo_planning"),
    note(3, "", "Issues get at most two labels.", 150, "", "thr_demo_archive"),
    note(4, "", "The old import stays until the last customer has moved.", 340, "prj_mock_deleted"),
    note(5, places.agent, "A release is blocked only by a failing check or an open urgent issue.", 48, places.project, "thr_demo_agent"),
    ...(places.lostAgent ? [
      note(6, places.lostAgent, "Answers to customers use first names.", 400),
      note(7, places.lostAgent, "Refunds up to 50 euros need no approval.", 390, places.project),
    ] : []),
  ];
}
