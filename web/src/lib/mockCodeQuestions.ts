import type { AgentAction, AgentMessage, AgentTaskRef, AgentThreadView, Task, TaskNews, TaskQuestion } from "./api";
import type { MockTaskAction } from "./mockTaskActions";

/*
 * Questions about the code in the demo, following the server
 * (internal/orchestrator/thread_code_question.go, task_question.go,
 * question_done.go): a task that only reads, answers with files and lines,
 * and is marked done by Delta Agent itself unless a person joined in.
 */

/** The commit that the demo's questions read. */
const COMMIT = "3f9c2ab14d7e60b8a1c5f2e9d4736b08c1a2e5f7";

/** How long the demo's agent looks before it answers (ms). */
export const ANSWER_AFTER = 5000;

/** What a question reads once its task runs. */
export const startReading = (question: TaskQuestion): void => {
  Object.assign(question, { reads: "worktree", commit: COMMIT, uncommitted: true });
};

/** The brief that Delta Agent writes around a question. */
export function questionBrief(question: string, earlier?: { question: string; answer: string }): string {
  return [
    `Answer this question about the code in this folder:\n\n${question}`,
    "Only read: change no file, start nothing and keep no work items. Name each place as path:line. Say what you are not certain of.",
    ...(earlier ? [`## The question before this one\n\n${earlier.question}`, `## What another agent answered then, from commit ${COMMIT.slice(0, 8)}\n\n${earlier.answer}`] : []),
  ].join("\n\n");
}

const SIGN_IN = [
  "The callback checks the state before it trades the code for a token.",
  "",
  "1. `internal/auth/login.go:41` makes a random state and stores it in a cookie that lasts ten minutes.",
  "2. `internal/auth/callback.go:88` compares the state in the address with that cookie, in constant time.",
  "3. Only then does [exchange](internal/auth/callback.go#L112) ask the provider for the token.",
  "",
  "**Not certain:** I found no test for a cookie that has expired. `internal/auth/callback_test.go` covers a wrong and a missing state.",
].join("\n");

const RETRIES = [
  "The limit is three attempts, set in `internal/worker/retry.go:19`. `RETRY_MAX` in the environment replaces it (`internal/config/env.go:57`).",
  "",
  "Between attempts it waits one, two and four seconds: `internal/worker/retry.go:34`.",
].join("\n");

/** What the demo's agent answers. */
export const mockCodeAnswer = (question: string): string => (/retr|attempt|limit/i.test(question) ? RETRIES : SIGN_IN);

/** What a demo reply asks when the person wants to know something about the code. */
export function demoCodeQuestion(content: string, earlier: readonly AgentMessage[]): MockTaskAction {
  const question = content.replace(/\s+/g, " ").trim();
  const before = earlier.flatMap(({ actions = [] }) => actions).filter(({ name, state }) => name === "ask_code" && state === "done").at(-1)?.tasks?.[0];
  return {
    name: "ask_code",
    input: {
      question,
      ...(/\bhard\b/i.test(content) ? { hard: true } : {}),
      ...(before && /\b(next|follow-up|same) question\b/i.test(content) ? { task_id: before.id } : {}),
    },
  };
}

const QUESTIONS = {
  answered: "How does the sign-in callback check the state, and where is that tested?",
  held: "Where is the retry limit of the worker set?",
} as const;

const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();

interface MessageSpec { role: "user" | "assistant" | "system"; kind: "text" | "status"; content: string; at: string }

/** The demo's two questions: one that Delta Agent closed, one that a person wrote in. */
export function mockQuestionTasks(repo: string): { task: Task; messages: MessageSpec[] }[] {
  const make = (id: string, asked: string, minutes: number, status: Task["status"], question: Partial<TaskQuestion>, model: Partial<Task>): Task => {
    const about: TaskQuestion = { text: asked, ...question };
    startReading(about);
    return {
      id, title: asked, prompt: questionBrief(asked), repo_path: repo, agent_kind: "claude", ...model, permission_mode: "read_only", worktree: true,
      status, question: about, created_at: at(minutes), updated_at: at(minutes - 3), ...(status === "done" ? { finished_at: at(minutes - 3) } : {}),
    };
  };
  const told = (task: Task, minutes: number): MessageSpec[] => [
    { role: "user", kind: "text", content: task.prompt, at: at(minutes) },
    { role: "assistant", kind: "text", content: mockCodeAnswer(task.title), at: at(minutes - 3) },
  ];
  const answered = make("tsk_01JCNQ1A7B9D2F4H6K8M0P3R5T", QUESTIONS.answered, 46, "done", { answered: true }, { agent_model: "claude-sonnet-5-6", agent_effort: "low" });
  const held = make("tsk_01JCNQ2C8E0G3J5L7N9Q1S4V6X", QUESTIONS.held, 31, "review", { taken_over: true, held: "person" }, { agent_kind: "codex", agent_model: "gpt-5.6-terra", agent_effort: "low" });
  return [
    { task: answered, messages: [...told(answered, 46), { role: "system", kind: "status", content: DONE, at: at(43) }] },
    { task: held, messages: [
      { role: "user", kind: "text", content: held.prompt, at: at(31) },
      { role: "assistant", kind: "text", content: "It is three attempts, in `internal/worker/retry.go:19`.", at: at(30) },
      { role: "user", kind: "text", content: "Can I change it without a new build?", at: at(29) },
      { role: "system", kind: "status", content: TAKEN, at: at(29) },
      { role: "assistant", kind: "text", content: RETRIES, at: at(28) },
    ] },
  ];
}

export const DONE = "Marked done by Delta Agent: the question is answered and nothing changed in its worktree.";
export const TAKEN = "You wrote in this task, so Delta Agent no longer closes it. Mark it done when you have what you need.";

/** What the agent says when a question is answered. */
export const answerNews = (title: string) => `The answer to **${title}** is in: you find it on its card, with the files and lines it rests on.`;

/** A conversation that asked both questions. */
export function seedQuestionThread(project: { id: string; name: string }, tasks: readonly AgentTaskRef[], agent?: string): AgentThreadView {
  const [answered, held] = tasks;
  const ask = (id: string, turn: number, about: AgentTaskRef, minutes: number): AgentAction => ({
    id: `act_demo_ask_${id}`, turn, name: "ask_code", state: "done", title: about.title, input: { project_id: project.id, question: about.title },
    project: { ...project, access: "ok" }, tasks: [about], created_at: at(minutes), updated_at: at(minutes),
  });
  const turn = (seq: number, minutes: number, content: string, reply: string, more: Partial<AgentMessage> = {}): AgentMessage[] => [
    { seq, turn: seq, role: "user", client_id: `demo:${seq}`, content, state: "completed", created_at: at(minutes), ...more },
    { seq: seq + 1, turn: seq, role: "assistant", content: reply, created_at: at(minutes) },
  ];
  const news: TaskNews[] = [{ ...answered, event: "answered" }];
  return {
    id: "thr_demo_code", title: "How sign-in works", archived: false, research: false, ...(agent ? { agent_id: agent } : {}),
    created_at: at(46), updated_at: at(28), last_activity_at: at(28),
    messages: [
      ...turn(1, 46, "How does the sign-in callback check the state? And is that tested?", "I asked a task to look in the code. It only reads, and the answer appears on its card.", { actions: [ask("1", 1, answered, 46)] }),
      ...turn(3, 43, "[Automatic message from Delta Agent, not from the person: tasks in this conversation have news.]",
        "The state is checked before the code is traded for a token, against a cookie that lasts ten minutes. A wrong and a missing state are tested; an expired cookie is not.\n\nThe places are in the answer on its card, read at commit `3f9c2ab1`.",
        { client_id: "followup:3", follow_up: { tasks: news } }),
      ...turn(5, 31, "And where is the retry limit of the worker set?", "That is another part of the code, so I asked it as a new question.", { actions: [ask("2", 5, held, 31)] }),
    ],
  };
}
