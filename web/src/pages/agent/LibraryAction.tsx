import type { ReactNode } from "react";
import { permissionModeLabel, useProjectSandboxed } from "../../components/PermissionModeField";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { formatList } from "../../lib/format";
import { lineDiff } from "../../lib/lineDiff";
import { Link } from "../../lib/router";
import type { ActionWords } from "./IssueChange";

/*
 * The cards and lines of what changes the library: save_skill, save_memory,
 * save_template and decide_learning
 * (internal/orchestrator/thread_library_actions.go). The text steers later
 * tasks, so a card shows all of it, and an edit its difference.
 * AgentActions.tsx holds what every action's card shares.
 */

const NAMES = ["save_skill", "save_memory", "save_template", "decide_learning"];

export const isLibraryAction = (action: AgentAction) => NAMES.includes(action.name);

type Kind = "skill" | "memory" | "template" | "learning";

const kindOf = (action: AgentAction): Kind =>
  action.name === "save_skill" ? "skill" : action.name === "save_memory" ? "memory" : action.name === "save_template" ? "template" : "learning";

/** What it does, to pick the words by. */
const verb = (action: AgentAction) =>
  action.name === "decide_learning" ? (action.input.decision === "dismiss" ? "dismiss" : "accept") : action.input.id ? "edit" : "create";

/** The words of a library change; undefined for any other action. */
export function libraryActionWords(action: AgentAction): ActionWords | undefined {
  if (!isLibraryAction(action)) return undefined;
  const values = { kind: kindOf(action), verb: verb(action) };
  return {
    ask: t("agentAction.library.ask", values),
    accept: t("agentAction.library.accept", values),
    running: t("agentAction.library.running", values),
    failed: t("agentAction.library.failed", values),
    rejected: t("agentAction.library.rejected", values),
  };
}

/** In place of a change to a project's library out of the person's reach. */
export function HiddenLibrary(): ReactNode {
  return (
    <p className="agent-filed__item">
      <span className="lamp" data-status="stopped" aria-hidden="true" />
      <span className="agent-action__line">{t("agentAction.library.hidden")}</span>
    </p>
  );
}

/** A finished change, with the way to where the person can edit or delete it. */
export function LibraryDone({ action }: { action: AgentAction }): ReactNode {
  return (
    <p className="agent-filed__item">
      <span className="lamp" data-status="done" aria-hidden="true" />
      <span className="agent-action__line">
        {t("agentAction.library.done", { kind: kindOf(action), verb: verb(action), title: action.title })}{" "}
        <Link to="/library">{t("agentAction.library.open")}</Link>
      </span>
    </p>
  );
}

/** A field of the card: its input name, and the words above its value. */
const FIELDS: [string, () => string][] = [
  ["name", () => t("agentAction.library.field.name")],
  ["summary", () => t("agentAction.library.field.summary")],
  ["description", () => t("agentAction.library.field.description")],
  ["when_to_use", () => t("agentAction.library.field.whenToUse")],
  ["content", () => t("agentAction.library.field.content")],
  ["instructions", () => t("agentAction.library.field.instructions")],
  ["prompt", () => t("agentAction.library.field.prompt")],
  ["category", () => t("agentAction.library.field.category")],
  ["importance", () => t("agentAction.library.field.importance")],
  ["pinned", () => t("agentAction.library.field.pinned")],
  ["scope", () => t("agentAction.library.field.scope")],
  ["group", () => t("agentAction.library.field.group")],
  ["tags", () => t("agentAction.library.field.tags")],
  ["agent_kind", () => t("agentAction.library.field.agent")],
  ["agent_model", () => t("agentAction.library.field.model")],
  ["agent_effort", () => t("agentAction.library.field.effort")],
  ["worktree", () => t("agentAction.library.field.worktree")],
];

function show(field: string, value: unknown): string {
  if (field === "scope") return value === "repo" ? t("agentAction.library.scope.repo") : t("agentAction.library.scope.project");
  if (typeof value === "boolean") return value ? t("agentAction.library.yes") : t("agentAction.library.no");
  if (Array.isArray(value)) return value.length ? formatList(value.map(String)) : t("agentAction.none");
  if (value === "" || value === undefined || value === null) return t("agentAction.none");
  return String(value);
}

/** A text as it becomes: every line, those taken out and put in marked. */
export function Difference({ before, after }: { before: string; after: string }): ReactNode {
  return (
    <div className="agent-library__diff">
      {lineDiff(before, after).map((line, i) => (
        <div key={i} className="agent-library__line" data-op={line.op}>
          <span className="agent-library__mark" aria-hidden="true">{line.op === "add" ? "+" : line.op === "del" ? "−" : ""}</span>
          {line.op === "same" ? null : (
            <span className="sr-only">{line.op === "add" ? t("agentAction.library.added") : t("agentAction.library.removed")} </span>
          )}
          <span>{line.text}</span>
        </div>
      ))}
    </div>
  );
}

/** Everything a library change writes: accepting covers exactly this. */
export function AskedLibrary({ action }: { action: AgentAction }): ReactNode {
  const { input, now } = action;
  const dismisses = input.decision === "dismiss";
  const sandboxed = useProjectSandboxed(action.project?.id);
  const permission = typeof now?.permission_mode === "string" ? now.permission_mode : "";
  const kept = typeof now?.name === "string" && input.name === undefined ? now.name : "";
  return (
    <div className="agent-file__shared-body">
      {kept ? <p className="agent-file__shared-title">{kept}</p> : null}
      {input.decision ? <p className="agent-file__hint">{t("agentAction.library.learningKind", { kind: String(input.kind) })}</p> : null}
      <dl className="agent-action__input">
        {FIELDS.map(([field, label]) => {
          const value = input[field];
          // A learning holds more than accepting it keeps empty.
          if (value === undefined || (action.name === "decide_learning" && (value === "" || value === 0))) return null;
          const before = now && field in now ? now[field] : undefined;
          const long = field === "content" || field === "instructions" || field === "prompt";
          return (
            <div key={field}>
              <dt>{label()}</dt>
              <dd>
                {before === undefined ? (
                  show(field, value)
                ) : long ? (
                  <Difference before={String(before)} after={String(value)} />
                ) : (
                  <>
                    <span className="agent-change__now">
                      <span className="sr-only">{t("agentAction.library.removed")} </span>
                      {show(field, before)}
                    </span>
                    {" → "}
                    <span className="agent-change__next">{show(field, value)}</span>
                  </>
                )}
              </dd>
            </div>
          );
        })}
      </dl>
      {permission ? <p className="agent-file__hint">{t("agentAction.library.permission", { mode: permissionModeLabel(null, permission, sandboxed) })}</p> : null}
      <p className="agent-file__hint">{dismisses ? t("agentAction.library.dismisses") : t("agentAction.library.steers")}</p>
    </div>
  );
}
