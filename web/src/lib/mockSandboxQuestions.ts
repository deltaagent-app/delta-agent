import type { SandboxQuestion, ServerEventType } from "./api";

/** The sandbox questions of the preview: one task asks for a host, a push and a tool. */
export function createSandboxQuestionsMock(deps: {
  taskId: string;
  projectId: string;
  runId: string;
  minutesAgo(minutes: number): string;
  nowIso(): string;
  emit(type: ServerEventType, taskId?: string): void;
  /** Whether the task's run is still at work. */
  live(taskId: string): boolean;
  /** Adds a host to a project's sandbox. */
  addHost(projectId: string, host: string): void;
  /** Allows a tool, or an API connection with an empty one, in a project. */
  allowTool(projectId: string, connectionId: string, tool: string): void;
}) {
  const { taskId: task_id, projectId: project_id, runId: run_id, minutesAgo } = deps;
  const of = { task_id, project_id, run_id };
  const questions: SandboxQuestion[] = [
    {
      ...of, id: "sbq_mock_push", kind: "push", branch: "structured-json-logs-c7f9h", commit: "4e7b20d91c55a0f3", commits: 2,
      reason: "The log shipper's own pipeline only runs on a pushed branch.",
      doing: "Bash: git commit -m \"Write every log line as JSON\"",
      status: "pending", created_at: minutesAgo(0.1),
    },
    {
      ...of, id: "sbq_mock_host", kind: "host", host: "logs.internal", port: 9200, private: true, address: "10.20.0.14",
      doing: "Bash: curl -s http://logs.internal:9200/_cluster/health",
      status: "pending", created_at: minutesAgo(0.2),
    },
    {
      ...of, id: "sbq_mock_tool", kind: "tool", connection_id: "con_mock_github", connection: "github", tool: "add_issue_comment",
      input: '{"owner":"acme","repo":"atlas","issue_number":214,"body":"Log lines are JSON now. <b>Please</b> check the shipper."}',
      doing: "github: issue_read 214", status: "pending", created_at: minutesAgo(0.3),
    },
    {
      ...of, id: "sbq_mock_connection", kind: "connection", connection_id: "con_mock_stripe", connection: "stripe",
      reason: "To read the test-mode events that the log lines name.", status: "allowed", scope: "task",
      created_at: minutesAgo(15), decided_at: minutesAgo(14), told_at: minutesAgo(14),
    },
    {
      ...of, id: "sbq_mock_allowed", kind: "host", host: "crates.io", port: 443, doing: "Bash: cargo add tracing-subscriber",
      status: "allowed", scope: "task", created_at: minutesAgo(19), decided_at: minutesAgo(18.8), told_at: minutesAgo(18.8),
    },
    {
      ...of, id: "sbq_mock_denied", kind: "host", host: "telemetry.example.com", port: 443, doing: "Bash: npm install",
      status: "denied", created_at: minutesAgo(22), decided_at: minutesAgo(21), told_at: minutesAgo(21),
    },
  ];
  const fail = (status: number, code: string, message: string) => ({ status, body: { error: { code, message } } });
  return {
    /** What the task's view and its dashboard entry add. */
    taskFields(taskId: string): { pending_sandbox_questions?: number; sandbox_questions?: SandboxQuestion[] } {
      const own = questions.filter((question) => question.task_id === taskId);
      const pending = deps.live(taskId) ? own.filter(({ status }) => status === "pending").length : 0;
      return { pending_sandbox_questions: pending || undefined, sandbox_questions: own.length ? structuredClone(own) : undefined };
    },
    route(method: string, pathname: string, body: unknown) {
      const match = pathname.match(/^\/api\/sandbox-questions\/([^/]+)\/answer$/);
      if (!match || method !== "POST") return null;
      const question = questions.find(({ id }) => id === decodeURIComponent(match[1]));
      if (!question) return fail(404, "not_found", "question not found");
      const answer = (body as { answer?: unknown } | null)?.answer;
      if (answer !== "task" && answer !== "project" && answer !== "no") return fail(400, "invalid", "answer must be task, project or no");
      if (question.status !== "pending") return fail(409, "conflict", `this question is answered already: ${question.status}`);
      if (answer === "project" && question.kind === "push") return fail(400, "invalid", "a push is allowed once, not for the project");
      question.status = answer === "no" ? "denied" : "allowed";
      question.scope = answer === "no" ? undefined : answer;
      question.decided_at = deps.nowIso();
      question.told_at = question.decided_at;
      if (answer === "project") {
        if (question.kind === "host") deps.addHost(question.project_id, `${question.host}:${question.port}`);
        else deps.allowTool(question.project_id, question.connection_id ?? "", question.tool ?? "");
      }
      deps.emit("task.updated", question.task_id);
      return { status: 200, body: { question: structuredClone(question), notified: true } };
    },
  };
}
