import type {
  AgentNotice, DialogRule, HealthCheck, PermissionMode, PlaceOptions, Project, ProjectPlace, Runner, SandboxChange, SandboxMove, SandboxMoveInput, SandboxPreview, SandboxState,
} from "./api";

/** A row with a permission mode of its own, as the mock's stores hold it. */
interface ModeRow {
  id: string;
  name: string;
  permission_mode?: PermissionMode | "";
  enabled?: boolean;
}

interface Answer {
  status: number;
  body: unknown;
}

const fail = (status: number, message: string): Answer => ({ status, body: { error: { code: status === 409 ? "illegal_transition" : "invalid_input", message } } });

const stateOf = (project: Project): SandboxState => (project.sandbox ? "sandbox" : "host");

/** The mode a new project in the sandbox starts with for one a person gave (startInSandbox on the server). */
export const modeInSandbox = (mode: PermissionMode): PermissionMode => (mode === "cli" || mode === "edit" ? "ask" : mode);

const NO_BWRAP: HealthCheck = {
  id: "security.project_sandbox", group: "security", title: "Project sandbox", status: "fail",
  summary: "bubblewrap (bwrap) is not installed",
  explain: "No task would start in the sandbox until this is solved.",
  fix: { text: "Install bubblewrap 0.8.0 or later, or turn on [container]", command: "sudo apt install bubblewrap" },
};

/** Whether the sandbox starts at a place, as internal/orchestrator/sandbox_engine.go finds it. */
function engineAt({ runner_id, runner_pool, runner_labels }: ProjectPlace, runners: Runner[], works: boolean): HealthCheck {
  const check = { id: "security.project_sandbox", group: "security", title: "Project sandbox" };
  if (!runner_id && !runner_pool) {
    return works ? { ...check, status: "ok", summary: "bubblewrap can start a project's sandbox here, without containers" } : NO_BWRAP;
  }
  const mine = runners.filter((runner) => (runner_id ? runner.id === runner_id : (runner_labels ?? []).every((label) => runner.labels.includes(label))));
  const up = mine.filter((runner) => runner.connected);
  const bad = up.find((runner) => runner.sandbox?.problem);
  if (bad && bad === up.at(-1)) {
    return {
      ...check, id: `security.runner_sandbox.${bad.id}`, title: `Project sandbox on runner ${bad.name}`, status: "fail",
      summary: `runner ${bad.name} cannot start a project's sandbox: no container engine answers there`,
      explain: "No task would start in the sandbox until this is solved.", detail: bad.sandbox?.detail,
      fix: { text: "Install or start Docker or Podman on the runner's machine" },
    };
  }
  if (up.length) return { ...check, status: "ok", summary: `runner ${up[0].name} can start a project's sandbox (Docker version 29.1.0)` };
  return {
    ...check, status: "warn",
    summary: "no runner could say now whether the sandbox starts there; if it cannot, a task fails at its start and never runs on the host instead",
  };
}

/** What a mode of the sandbox means on the host (modeOnHost on the server). */
function onHost(mode: string): string {
  switch (mode) {
    case "read_only": return "on_host_read_only";
    case "ask": return "on_host_ask";
    case "sandbox": return "on_host_unattended";
    case "full": return "on_host_full";
  }
  return "inherits";
}

/** What a stored mode becomes in the sandbox (modeIntoSandbox on the server). */
function intoSandbox(kind: string, stored: string): Pick<SandboxChange, "to" | "effect" | "choose"> {
  const alone = kind === "schedule" || kind === "trigger";
  switch (stored || (kind === "project_unattended" ? "sandbox" : alone || kind === "project_default" ? "cli" : "")) {
    case "":
      return { to: "", effect: "inherits" };
    case "cli":
      return alone || kind === "project_unattended" ? { to: "", effect: "own_rules", choose: true } : { to: "ask", effect: "own_rules" };
    case "read_only":
      return { to: "read_only", effect: "commands" };
    case "sandbox":
      return { to: "sandbox", effect: "unattended" };
    case "full":
      return { to: "full", effect: "no_machine" };
  }
  return { to: "ask", effect: "no_questions" };
}

/**
 * What changes when a project goes to the sandbox or to the host, and the
 * change itself, as internal/orchestrator/sandbox_move.go makes them. Folder
 * trust is remembered here; the rows belong to the mock's own stores.
 */
export function createSandboxMoveMock({ rows, rules, notice, acceptNotice, tasks, makeId, now, runners = () => [], works = () => true }: {
  rows: (project: Project) => { kind: "template" | "profile" | "schedule" | "trigger"; rows: ModeRow[] }[];
  rules: (project: Project) => DialogRule[];
  notice: () => AgentNotice;
  acceptNotice: () => void;
  tasks: (project: Project) => { queued: number; live: number };
  makeId: () => string;
  now: () => string;
  runners?: () => Runner[];
  /** Whether the sandbox can start on this machine. */
  works?: () => boolean;
}) {
  const moves = new Map<string, SandboxMove[]>();
  const trusted = new Set<string>();
  const last = (project: Project) => {
    const move = moves.get(project.id)?.find((made) => !made.undone_at && made.from === "host" && made.to === "sandbox");
    return move?.to === stateOf(project) ? move : undefined;
  };

  const modeRows = (project: Project): (ModeRow & { kind: string })[] => [
    { kind: "project_default", id: project.id, name: "", permission_mode: project.permission_mode },
    { kind: "project_unattended", id: project.id, name: "", permission_mode: project.unattended_permission_mode },
    ...rows(project).flatMap((group) => group.rows.map((row) => ({ ...row, kind: group.kind }))),
  ];

  function plan(project: Project, to: string): SandboxPreview | Answer {
    const from = stateOf(project);
    if (to !== "sandbox" && to !== "host") return fail(400, "to must be sandbox or host");
    if (to === "sandbox" && from === to) return fail(409, "the project runs its tasks in the sandbox already");
    const undoes = from === "sandbox" ? last(project) : undefined;
    const hosts = [...(project.sandbox_settings?.hosts ?? [])];
    const changes: SandboxChange[] = [];
    if (to === "sandbox") {
      for (const row of modeRows(project)) {
        const stored = row.permission_mode ?? "";
        changes.push({ kind: row.kind, id: row.id, name: row.name, off: row.enabled === false || undefined, from: stored, ...intoSandbox(row.kind, stored) });
      }
      for (const rule of rules(project)) {
        const change = { kind: "rule", id: rule.id, name: rule.pattern, from: "", to: "", rule_kind: rule.kind, rule_match: rule.match };
        if (!rule.enabled) changes.push({ ...change, off: true, effect: "rule_off" });
        else if (rule.kind === "tool") changes.push({ ...change, effect: "tool_unknown" });
        else if (rule.kind !== "fetch") changes.push({ ...change, effect: "rule_stops" });
        else if (hosts.includes(rule.pattern)) changes.push({ ...change, host: rule.pattern, effect: "host_listed" });
        else {
          hosts.push(rule.pattern);
          changes.push({ ...change, host: rule.pattern, effect: "host_added" });
        }
      }
    } else if (from === "sandbox") {
      for (const row of modeRows(project)) {
        const before = undoes?.changes.find((change) => change.kind === row.kind && change.id === row.id);
        const stored = row.permission_mode ?? "";
        const change = { kind: row.kind, id: row.id, name: row.name, off: row.enabled === false || undefined, from: stored, to: stored };
        if (undoes && !before) changes.push({ ...change, effect: "made_since" });
        else if (before && before.to !== stored) changes.push({ ...change, effect: "edited_since" });
        else if (before && before.from !== stored) changes.push({ ...change, to: before.from, effect: "restored" });
        else changes.push({ ...change, effect: onHost(stored) });
      }
      for (const rule of rules(project)) {
        if (rule.enabled) changes.push({ kind: "rule", id: rule.id, name: rule.pattern, from: "", to: "", effect: "rule_works" });
      }
      for (const change of undoes?.changes ?? []) {
        if (change.effect === "host_added" && hosts.includes(change.host ?? "")) {
          hosts.splice(hosts.indexOf(change.host ?? ""), 1);
          changes.push({ ...change, effect: "host_removed" });
        } else if (change.effect === "trusted") changes.push({ ...change, effect: "trust_removed" });
        else if (change.effect === "accepted") changes.push({ ...change, effect: "stays" });
      }
    }
    const engine = to === "sandbox" ? engineAt(project, runners(), works()) : undefined;
    return {
      project_id: project.id, from, to, changes, hosts,
      revision: JSON.stringify([from, to, changes, hosts, project.host_note]),
      note: project.host_note,
      restores: undoes?.before,
      undoes,
      ...(engine
        ? {
            trust: ["claude", "codex"].map((agent) => ({ agent, path: project.path, trusted: trusted.has(`${agent} ${project.path}`) })),
            claude_warning: notice(),
            engine,
          }
        : {}),
      ...tasks(project),
      blocked: engine?.status === "fail",
    };
  }

  function move(project: Project, input: SandboxMoveInput): Answer | Project {
    const made = plan(project, input.to);
    if ("status" in made) return made;
    if (made.revision !== input.revision) {
      return fail(409, "something in the project changed since this preview, so nothing was moved: look at the new preview");
    }
    if (made.blocked) return fail(409, `the sandbox cannot start there, so the project was not changed: ${made.engine?.summary}`);
    const note = input.note === undefined ? made.restores : input.note.trim() ? { note: input.note.trim(), by: "Operator", by_id: "operator", at: now() } : undefined;
    if (made.from === made.to && note?.note === made.note?.note) return fail(409, "the project runs its tasks on the host already");
    const changes = made.changes.map((change) => ({
      ...change,
      to: change.choose ? (input.choices?.find((choice) => choice.kind === change.kind && choice.id === change.id)?.mode ?? "") : change.to,
    }));
    if (changes.some((change) => change.choose && !change.to)) return fail(400, "choose a permission mode for every schedule and trigger");
    for (const agent of input.trust ?? []) {
      trusted.add(`${agent} ${project.path}`);
      changes.push({ kind: "folder_trust", agent, name: project.path, from: "", to: "", effect: "trusted" });
    }
    if (input.accept_claude_warning) {
      acceptNotice();
      changes.push({ kind: "agent_notice", id: notice().id, agent: "claude", from: "", to: "", effect: "accepted" });
    }
    for (const change of changes) {
      const mode = (change.to || undefined) as PermissionMode | undefined;
      if (change.effect === "trust_removed") trusted.delete(`${change.agent} ${change.name}`);
      if (change.kind === "project_default") project.permission_mode = mode ?? "cli";
      else if (change.kind === "project_unattended") project.unattended_permission_mode = mode ?? "sandbox";
      else {
        const row = rows(project).find((group) => group.kind === change.kind)?.rows.find(({ id }) => id === change.id);
        if (row) row.permission_mode = mode;
      }
    }
    const at = now();
    const record: SandboxMove = {
      id: makeId(), project_id: project.id, from: made.from, to: made.to, changes, by: "Operator", by_id: "operator", at,
      ...(made.to === "host" && note ? { note: note.note } : {}), before: made.note, undoes: made.undoes?.id,
    };
    if (made.undoes) made.undoes.undone_at = at;
    moves.set(project.id, [record, ...(moves.get(project.id) ?? [])]);
    project.sandbox = made.to === "sandbox";
    project.sandbox_settings = { ...project.sandbox_settings, hosts: made.hosts };
project.host_note = made.to === "host" ? note : undefined;
    return project;
  }

  return {
    preview: (project: Project, to: string): Answer => {
      const made = plan(project, to);
      return "status" in made ? made : { status: 200, body: made };
    },
    move,
    history: (project: Project): { moves: SandboxMove[] } => ({ moves: moves.get(project.id) ?? [] }),
    /** GET /api/projects/places: what a person should know there before they choose. */
    places(place: ProjectPlace): PlaceOptions {
      const engine = engineAt(place, runners(), works());
      return { engine, blocked: engine.status === "fail", containers: false };
    },
    /** What a request to create a project chose, or the refusal. */
    chosen(runsIn: unknown, place: ProjectPlace): SandboxState | Answer {
      if (runsIn !== "sandbox" && runsIn !== "host") {
        return fail(400, 'choose where the project\'s tasks run: runs_in must be "sandbox" (Delta Agent\'s sandbox) or "host" (this machine, with each agent\'s own permission flags)');
      }
      const engine = engineAt(place, runners(), works());
      if (runsIn === "sandbox" && engine.status === "fail") {
        return fail(409, `the sandbox cannot start there, so the project was not created: ${engine.summary}. ${engine.fix?.text}`);
      }
      return runsIn;
    },
    /** Puts a new project in the sandbox, with the history that starts there. */
    born(project: Project) {
      project.sandbox = true;
      project.permission_mode = modeInSandbox(project.permission_mode);
      project.unattended_permission_mode = modeInSandbox(project.unattended_permission_mode);
      moves.set(project.id, [{ id: makeId(), project_id: project.id, from: "", to: "sandbox", changes: [], by: "Operator", by_id: "operator", at: now() }]);
    },
  };
}
