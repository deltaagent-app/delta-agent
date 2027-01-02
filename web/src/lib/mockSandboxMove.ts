import type {
  AgentNotice, DialogRule, PermissionMode, Project, SandboxChange, SandboxMove, SandboxMoveInput, SandboxPreview, SandboxState,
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

const fail = (status: number, message: string): Answer => ({ status, body: { error: { code: status === 409 ? "conflict" : "invalid", message } } });

const stateOf = (project: Project): SandboxState => (project.sandbox ? "sandbox" : project.sandbox_exception ? "outside" : "off");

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
 * The preview of a project's move into the sandbox, back or outside it, and the
 * move itself, as internal/orchestrator/sandbox_move.go makes them. Folder
 * trust is remembered here; the rows belong to the mock's own stores.
 */
export function createSandboxMoveMock({ rows, rules, notice, acceptNotice, tasks, makeId, now }: {
  rows: (project: Project) => { kind: "template" | "profile" | "schedule" | "trigger"; rows: ModeRow[] }[];
  rules: (project: Project) => DialogRule[];
  notice: () => AgentNotice;
  acceptNotice: () => void;
  tasks: (project: Project) => { queued: number; live: number };
  makeId: () => string;
  now: () => string;
}) {
  const moves = new Map<string, SandboxMove[]>();
  const trusted = new Set<string>();
  const last = (project: Project) => {
    const move = moves.get(project.id)?.find((made) => !made.undone_at && !made.undoes);
    return move?.to === stateOf(project) ? move : undefined;
  };

  const modeRows = (project: Project): (ModeRow & { kind: string })[] => [
    { kind: "project_default", id: project.id, name: "", permission_mode: project.permission_mode },
    { kind: "project_unattended", id: project.id, name: "", permission_mode: project.unattended_permission_mode },
    ...rows(project).flatMap((group) => group.rows.map((row) => ({ ...row, kind: group.kind }))),
  ];

  function plan(project: Project, to: string): SandboxPreview | Answer {
    const from = stateOf(project);
    const undoes = to === "back" || from === "sandbox" ? last(project) : undefined;
    const hosts = [...(project.sandbox_settings?.hosts ?? [])];
    const changes: SandboxChange[] = [];
    let target: SandboxState = to as SandboxState;
    if (to === "back") {
      if (from === "off") return fail(409, "the project has not moved, so there is nothing to go back to");
      if (!undoes && from === "outside") return fail(409, "the project left the sandbox for this exception: move it back into the sandbox");
      target = undoes ? undoes.from : "off";
    } else if (to !== "sandbox" && to !== "outside") {
      return fail(400, "to must be sandbox, outside or back");
    } else if (from === to) {
      return fail(409, to === "sandbox" ? "the project runs its tasks in the sandbox already" : "the project runs its tasks outside the sandbox already");
    }
    if (target === "sandbox") {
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
        if (!before) {
          if (undoes) changes.push({ ...change, effect: "made_since" });
        } else if (before.to !== stored) changes.push({ ...change, effect: "edited_since" });
        else if (before.from !== stored) changes.push({ ...change, to: before.from, effect: "restored" });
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
    return {
      project_id: project.id, from, to: target, back: to === "back", changes, hosts,
      revision: JSON.stringify([from, target, changes, hosts]),
      exception: project.sandbox_exception,
      restores: to === "back" ? undoes?.exception : undefined,
      undoes,
      ...(target === "sandbox"
        ? {
            trust: ["claude", "codex"].map((agent) => ({ agent, path: project.path, trusted: trusted.has(`${agent} ${project.path}`) })),
            claude_warning: notice(),
            engine: {
              id: "security.project_sandbox", group: "security", title: "Project sandbox",
              ...(project.runner_id || project.runner_pool
                ? { status: "warn", summary: "this project runs on remote runners, so whether the sandbox starts shows only when a task does" }
                : { status: "ok", summary: "bubblewrap can start a project's sandbox here, without containers" }),
            },
          }
        : {}),
      ...tasks(project),
      blocked: false,
    };
  }

  function move(project: Project, input: SandboxMoveInput): Answer | Project {
    const made = plan(project, input.to);
    if ("status" in made) return made;
    if (made.revision !== input.revision) {
      return fail(409, "something in the project changed since this preview, so nothing was moved: look at the new preview");
    }
    const reason = input.reason?.trim() ?? "";
    if (input.to === "outside" && !reason) return fail(400, "say why the project runs outside the sandbox: reason is required");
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
      ...(reason ? { reason } : {}), exception: made.exception, undoes: made.undoes?.id,
    };
    if (made.undoes) made.undoes.undone_at = at;
    moves.set(project.id, [record, ...(moves.get(project.id) ?? [])]);
    project.sandbox = made.to === "sandbox";
    project.sandbox_settings = { ...project.sandbox_settings, hosts: made.hosts };
    project.sandbox_exception = made.to !== "outside" ? undefined : input.to === "back" ? made.restores : { reason, by: "Operator", by_id: "operator", at };
    return project;
  }

  return {
    preview: (project: Project, to: string): Answer => {
      const made = plan(project, to);
      return "status" in made ? made : { status: 200, body: made };
    },
    move,
    history: (project: Project): { moves: SandboxMove[]; back?: SandboxState } => {
      const back = plan(project, "back");
      return { moves: moves.get(project.id) ?? [], back: "status" in back ? undefined : back.to };
    },
  };
}
