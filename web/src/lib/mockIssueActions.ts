import type { AgentAction, AgentPlan, IssueDetail, IssueRef, IssueStatus, IssueTrackerProvider, PlanIssue } from "./api";
import type { MockResponse } from "./mock";

/*
 * What a demo agent changes in issues, following the server
 * (internal/orchestrator/thread_issue_actions.go): the same inputs, the same
 * reasons to wait and the same traces on the timeline. The issues themselves
 * live in mockIssues.ts.
 */

/** Who a change is by: the agent, for the person whose thread it is. */
export interface AgentBy {
  agent: string;
  actor?: { id: string; name: string };
}

type Input = Record<string, unknown>;

export interface AgentIssues {
  /** An issue of the project by identifier or id. */
  detail(ref: unknown, projectId: string): IssueDetail | undefined;
  /** The tracker that accepting an issue of the project creates it in. */
  exportsTo(projectId: string): IssueTrackerProvider | undefined;
  /** Files an issue with the Agent origin: 201 with its IssueRef, or the error. */
  create(by: AgentBy, projectId: string, input: Input): MockResponse;
  /** Changes, comments on or triages an issue as the agent. */
  change(by: AgentBy, id: string, what: "update" | "comment" | "accept" | "dismiss", input: Input): MockResponse;
  /** Closes a step of an approved plan as the agent that finished its task. */
  close(by: AgentBy, id: string, task: string): void;
  /** Closes an issue as done on the agent's judgement, or because the person accepted that. */
  judged(by: AgentBy, id: string, reason: string, accepted: boolean): void;
  /** Starts a task for an issue as the agent: 201 with the issue and its task. */
  start(by: AgentBy, id: string, input: Input): Promise<MockResponse>;
  /** The issue it stands after in the order, "" for the first. */
  place(id: string): string;
  /** Cancels or reopens an issue, with the reason the person accepted. */
  move(by: AgentBy, id: string, to: IssueStatus, reason: string): MockResponse;
  /** Saves a view of issues: 201 with it, or the error. */
  saveView(projectId: string, input: Input): MockResponse;
  /** Puts fields back to what they were, as the person themselves. */
  putBack(id: string, fields: Input): MockResponse;
}

/** An action a demo reply asks for; its project is where the agent acts. */
export interface MockAction {
  name: "create_issue" | "update_issue" | "comment_issue" | "triage_issue" | "close_issue" | "cancel_issue" | "reopen_issue" | "save_view";
  input: Input;
}

const PRIORITY_WORDS = ["none", "urgent", "high", "medium", "low"];
const TRACKED = ["title", "description", "priority", "labels"];
const VIEW_FILTERS = ["status", "priority", "labels", "assignee", "query", "show_closed"];

const text = (value: unknown) => (typeof value === "string" ? value : "");
const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);
const FIELD_WORDS: Record<string, string> = { parent_id: "parent", blocked_by: "blockers", rank: "place in the order" };
const ENDED = ["done", "failed", "stopped"];
const CLOSED = ["done", "cancelled"];
const UNDOABLE = ["update_issue", "triage_issue", "close_issue"];
const toRef = ({ id, identifier, title, status, priority }: IssueDetail): IssueRef => ({ id, identifier, title, status, priority });

export function createIssueActionsMock(issues: AgentIssues & {
  /** Whether the work of a task that is done is merged, or there is none; absent when nothing says. */
  merged?(task: string): boolean;
}, fail: (status: number, code: string, message: string) => MockResponse) {
  /** What a change replaced and what it put there, by action; it goes when the demo reloads. */
  const replaced = new WeakMap<object, { was: Input; put: Input }>();

  /** The fields of an issue that an agent can change, as its input names them. */
  const valuesOf = (issue: IssueDetail): Input => ({
    title: issue.title, description: issue.description, priority: issue.priority, labels: issue.labels, status: issue.status,
    assignee: issue.assignee ?? "", parent_id: issue.parent?.identifier ?? "", blocked_by: issue.blocked_by_issues.map((blocker) => blocker.identifier).sort(),
    rank: issues.place(issue.id),
  });

  /** The action's title, and what its card says besides the input. */
  function describe({ name, input }: Pick<AgentAction, "name" | "input">, project: string): Pick<AgentAction, "title" | "issue" | "tracker" | "now" | "refs"> {
    const refs = [input.parent, input.before, input.after, input.into, ...list(input.blocked_by)]
      .filter(Boolean).map((ref) => issues.detail(ref, project)).filter((issue) => issue !== undefined).map(toRef);
    const named = refs.length ? { refs } : {};
    if (name === "create_issue") return { title: text(input.title), ...named };
    if (name === "save_view") return { title: text(input.name) };
    const issue = issues.detail(input.issue, project);
    if (!issue) return { title: text(input.issue), ...named };
    const values: Input = {
      title: issue.title, description: issue.description, priority: issue.priority, labels: issue.labels, status: issue.status,
      assignee: issue.assignee ?? "", parent: issue.parent?.identifier ?? "", blocked_by: issue.blocked_by_issues.map((blocker) => blocker.identifier),
    };
    const now = Object.fromEntries(Object.keys(values).filter((key) => key in input)
      .map((key) => [key === "parent" ? "parent_id" : key, values[key]]));
    let tracker = issue.external?.provider;
    if (name === "update_issue" && !TRACKED.some((field) => field in input)) tracker = undefined;
    if (input.decision === "accept") tracker ??= issues.exportsTo(project);
    if (input.decision === "merge") tracker ??= issues.detail(input.into, project)?.external?.provider;
    if (name === "cancel_issue" || name === "reopen_issue") {
      // What stays as it is, as statusDecision on the server tells the card.
      const open = issue.task_list.filter(({ status }) => !ENDED.includes(status)).map(({ title }) => title);
      const subs = issue.children.filter(({ status }) => !CLOSED.includes(status));
      const waiting = name === "cancel_issue" ? issue.blocking : [];
      const left = [...subs, ...waiting];
      return {
        title: issue.identifier, issue: toRef(issue), ...(tracker ? { tracker } : {}),
        ...(left.length ? { refs: left.map(({ identifier }) => issues.detail(identifier, project)).filter((ref) => ref !== undefined).map(toRef) } : {}),
        now: {
          status: issue.status,
          ...(open.length ? { open_tasks: open } : {}),
          ...(subs.length ? { open_sub_issues: subs.map(({ identifier }) => identifier) } : {}),
          ...(waiting.length ? { waiting_issues: waiting.map(({ identifier }) => identifier) } : {}),
        },
      };
    }
    return {
      title: issue.identifier, issue: toRef(issue), ...named,
      ...(tracker ? { tracker } : {}), ...(Object.keys(now).length ? { now } : {}),
    };
  }

  function create(by: AgentBy, project: string, input: Input): MockResponse {
    const file = (fields: Input, more: Input) => issues.create(by, project, {
      title: fields.title, description: fields.description, labels: fields.labels,
      priority: Math.max(0, PRIORITY_WORDS.indexOf(text(fields.priority))), status: input.status ?? "triage", ...more,
    });
    const made = file(input, { ...(input.parent ? { parent_id: input.parent } : {}), blocked_by: list(input.blocked_by) });
    if (made.status !== 201) return made;
    const ids: string[] = [];
    for (const sub of list(input.sub_issues) as Input[]) {
      const filed = file(sub, {
        parent_id: (made.body as IssueRef).id, blocked_by: list(sub.blocked_by).map((step) => ids[Number(step) - 1]),
      });
      if (filed.status !== 201) return filed;
      ids.push((filed.body as IssueRef).id);
    }
    return made;
  }

  /** Files the issues of an approved plan, blockers first: their ids by item, the parent's under "". */
  function filePlan(by: AgentBy, project: string, { parent, items }: Pick<AgentPlan, "parent" | "items">): Map<string, string> | MockResponse {
    const ids = new Map<string, string>();
    const file = (key: string, { title, description, priority, labels }: PlanIssue, more: Input): MockResponse | null => {
      const made = issues.create(by, project, { title, description, priority, labels, status: "todo", ...more });
      if (made.status !== 201) return made;
      ids.set(key, (made.body as IssueRef).id);
      return null;
    };
    let failed = file("", parent, {});
    for (let left = items; left.length && !failed; left = left.filter(({ id }) => !ids.has(id))) {
      const next = left.find(({ blocked_by = [] }) => blocked_by.every((id) => ids.has(id)));
      if (!next) return fail(400, "invalid_input", "these items wait for each other");
      failed = file(next.id, next, { parent_id: ids.get(""), blocked_by: next.blocked_by?.map((id) => ids.get(id)) ?? [] });
    }
    return failed ?? ids;
  }

  /** Does what the action asks: a success holds the issue's IssueRef. */
  function carryOut(by: AgentBy, action: Pick<AgentAction, "name" | "input" | "approval">, project: string): MockResponse {
    const before = UNDOABLE.includes(action.name) ? issues.detail(action.input.issue, project) : undefined;
    const answer = make(by, action, project);
    const after = before && issues.detail(before.id, project);
    if (answer.status >= 300 || !after) return answer;
    // An edit says what it changed; a decision moves the issue out of triage.
    const event = after.events.at(-1);
    const fields = action.name === "triage_issue" || action.name === "close_issue" ? ["status"] : event?.type === "issue.updated" && event.id !== before.events.at(-1)?.id ? list(event.payload?.fields).map(String) : [];
    if (fields.length) {
      const [was, put] = [valuesOf(before), valuesOf(after)].map((values) => Object.fromEntries(fields.map((field) => [field, values[field]])));
      replaced.set(action, { was: was!, put: put! });
    }
    return answer;
  }

  /** Whether undo may put back what this action changed. */
  const canUndo = (action: AgentAction) => action.state === "done" && !action.undone_at && replaced.has(action);

  /** Puts back all of what an action changed or, when any of it was changed since, nothing. */
  function undo(action: AgentAction, project: string): MockResponse {
    const conflict = (why: string) => fail(409, "conflict", why);
    if (action.state !== "done") return conflict(`this action is ${action.state}: there is nothing to put back`);
    if (!UNDOABLE.includes(action.name)) return conflict("a change of this kind cannot be put back");
    const change = replaced.get(action);
    if (!change) return conflict("Delta Agent did not keep what was there before this change");
    const issue = issues.detail(action.issue?.id, project);
    if (!issue) return fail(404, "not_found", "issue not found");
    const now = valuesOf(issue);
    const later = Object.keys(change.put).find((field) => JSON.stringify(now[field]) !== JSON.stringify(change.put[field]));
    if (later) return conflict(`the ${FIELD_WORDS[later] ?? later} of ${issue.identifier} was changed since, so nothing is put back`);
    if (action.name === "triage_issue" && issue.task_list.some((task) => !ENDED.includes(task.status))) {
      return conflict(`${issue.identifier} has a task that is not finished: it cannot go back to ${text(change.was.status)}`);
    }
    return issues.putBack(issue.id, change.was);
  }

  const delivered = (input: Input, project: string) =>
    Boolean(issues.detail(input.issue, project)?.task_list.some(({ status }) => status === "done"));

  /** Why an agent cannot close an issue, card or not: issueFacts on the server. */
  function blocked(input: Input, project: string): MockResponse | null {
    const issue = issues.detail(input.issue, project);
    if (!issue) return fail(404, "not_found", `issue ${text(input.issue)} not found`);
    if (issue.status === "done" || issue.status === "cancelled") return fail(409, "conflict", `${issue.identifier} is ${issue.status} already`);
    const why: string[] = [];
    if (issue.status === "triage" || issue.status === "deferred") why.push(`it is in ${issue.status}, and the person decides whether it is work at all`);
    if (issue.events.some(({ type, payload }) => type === "issue.status" && CLOSED.includes(text(payload?.from)) && !CLOSED.includes(text(payload?.to)))) {
      why.push("it was closed before and opened again, so a person decides when it is done");
    }
    const open = issue.children.filter(({ status }) => !CLOSED.includes(status));
    if (open.length) why.push(`sub-issues are still open: ${open.map(({ identifier }) => identifier).join(", ")}`);
    let done = false;
    for (const task of issue.task_list) {
      const is = (what: string) => why.push(`its task "${task.title}": ${what}`);
      if (task.status === "done") {
        done = true;
        if (issues.merged?.(task.id) === false) is("its commits are not merged, and it has no merged request");
      } else if (!ENDED.includes(task.status)) is(task.status === "review" ? "it is in review and not marked done" : `it is not finished (${task.status.replaceAll("_", " ")})`);
      else if (!done) is(`it is ${task.status}, and no later task of this issue finished the work`);
    }
    return why.length ? fail(409, "conflict", `${issue.identifier} stays open: ${why.join("; ")}`) : null;
  }

  function make(by: AgentBy, { name, input, approval }: Pick<AgentAction, "name" | "input" | "approval">, project: string): MockResponse {
    if (name === "create_issue") return create(by, project, input);
    if (name === "save_view") {
      const filters = Object.fromEntries(VIEW_FILTERS.filter((key) => key in input).map((key) => [
        ({ status: "statuses", priority: "priorities", assignee: "assignees" } as Record<string, string>)[key] ?? key,
        key === "priority" ? list(input[key]).map((word) => PRIORITY_WORDS.indexOf(text(word))) : input[key],
      ]));
      return issues.saveView(project, { name: input.name, layout: input.layout ?? "list", group_by: input.group_by ?? "status", filters });
    }
    const issue = issues.detail(input.issue, project);
    if (!issue) return fail(404, "not_found", `issue ${text(input.issue)} not found`);
    const done = (answer: MockResponse): MockResponse =>
      answer.status < 300 ? { status: 200, body: toRef(answer.body as IssueDetail) } : answer;
    if (name === "comment_issue") return done(issues.change(by, issue.id, "comment", { body: input.comment }));
    if (name === "update_issue") {
      const { issue: _issue, project_id: _project, parent, priority, ...fields } = input;
      return done(issues.change(by, issue.id, "update", {
        ...fields, ...(parent === undefined ? {} : { parent_id: parent }),
        ...(priority === undefined ? {} : { priority: PRIORITY_WORDS.indexOf(text(priority)) }),
      }));
    }
    if (name === "close_issue") {
      const refused = blocked(input, project);
      if (refused) return refused;
      issues.judged(by, issue.id, text(input.reason), Boolean(approval));
      const closed = issues.detail(issue.id, project);
      return closed ? { status: 200, body: toRef(closed) } : fail(404, "not_found", "issue not found");
    }
    if (name === "cancel_issue" || name === "reopen_issue") {
      const closed = CLOSED.includes(issue.status);
      if (name === "cancel_issue" && (closed || issue.status === "triage" || issue.status === "deferred")) {
        return fail(409, "conflict", `${issue.identifier} is ${issue.status}: only accepted open work is cancelled`);
      }
      if (name === "reopen_issue" && !closed) return fail(409, "conflict", `${issue.identifier} is not closed`);
      const to = name === "cancel_issue" ? "cancelled" : text(input.to) === "todo" ? "todo" : "backlog";
      return done(issues.move(by, issue.id, to, text(input.reason)));
    }
    if (issue.status !== "triage" && issue.status !== "deferred") {
      return fail(409, "conflict", `issue ${issue.identifier} is ${issue.status}, not in triage or deferred`);
    }
    if (input.decision === "accept") return done(issues.change(by, issue.id, "accept", { status: input.to ?? "backlog" }));
    if (input.decision !== "merge") return done(issues.change(by, issue.id, "dismiss", {}));
    const into = issues.detail(input.into, project);
    if (!into) return fail(404, "not_found", `issue ${text(input.into)} not found`);
    issues.change(by, into.id, "comment", { body: `Merged from ${issue.identifier}: ${issue.title}\n\n${issue.description}` });
    issues.change(by, issue.id, "comment", { body: [`Merged into ${into.identifier}.`, into.external?.url].filter(Boolean).join(" ") });
    return done(issues.change(by, issue.id, "dismiss", { into: into.identifier, into_id: into.id }));
  }

  /**
   * Closes a step of a plan once the agent finished its task, as closeStep on
   * the server: only from review, with no other task or sub-issue open.
   */
  function closeStep(by: AgentBy, id: string, project: string, task: string) {
    const issue = issues.detail(id, project);
    if (issue?.status !== "in_review" || issue.task_list.some(({ status }) => !ENDED.includes(status))) return;
    if (issue.sub_issues.total > issue.sub_issues.closed) return;
    issues.close(by, issue.id, task);
  }

  return { describe, carryOut, filePlan, closeStep, blocked, delivered, canUndo, undo, detail: issues.detail, exportsTo: issues.exportsTo };
}
