import type { ActionRequest, AgentAction, AgentMessage, AgentTaskRef, AgentThreadView, RequestAdvice, TaskNews, TurnFollowUp } from "./api";
import { answerNews } from "./mockCodeQuestions";
import type { MockReplyPlan } from "./mockThreads";

/*
 * Automatic turns of the demo, following the server
 * (internal/orchestrator/thread_follow_ups.go): news of a task that a thread's
 * agent started begins one turn that nobody typed, together with what came in
 * since, and only so often without the person.
 */

/** model.MaxFollowUpsInRow: without a limit it counts only turns that told nothing new. */
const IN_A_ROW = 5;
/** Turns after a start that push its card out of a thread's newest ones (ChatPane.tsx, TURN_WINDOW). */
const LONG = 45;
/** How long news waits for more of it, and how often a pause is looked at again (ms). */
const GATHER = 1500;
const PAUSED = 5000;

/** What the person set themselves: they are not told of it. */
const CHOSEN: readonly string[] = ["agent_paused", "off"];

const TEXT = "[Automatic message from Delta Agent, not from the person: tasks in this conversation have news.]";
const EVENTS: Record<string, TaskNews["event"] | undefined> = { review: "review", failed: "failed", needs_input: "question" };
const STARTS: readonly string[] = ["start_issue", "start_task", "ask_code", "retry_task", "start_queued_task", "follow_up_task", "run_automation"];

export function createFollowUpsMock(deps: {
  task(id: string): AgentTaskRef | undefined;
  /** Whether the task is a question about the code that Delta Agent closed. */
  answered?(id: string): boolean;
  /** Whether a check of the task still runs: its news waits for the result. */
  checking?(id: string): boolean;
  /** Every thread there is, with whose it is. */
  threads(): Iterable<[owner: string, thread: AgentThreadView]>;
  paused(): boolean;
  /** Whether the person paused the agent, and how many turns a day they let it begin by itself, or that there is no limit. */
  agent(owner: string, agent: string | undefined): { paused: boolean; turns: number; unlimited?: boolean };
  changed(thread: AgentThreadView): void;
  /** Starts the turn; ended is called with its opener. */
  start(owner: string, thread: AgentThreadView, opener: Pick<AgentMessage, "content" | "follow_up">, ended: (opener: AgentMessage) => void): void;
  /** The thread waits for the person. */
  waits(thread: string): void;
  /** There is news for the thread: that is activity. */
  settled?(thread: AgentThreadView): void;
}) {
  const seen = new Map<string, string>();
  const news = new Map<AgentThreadView, { owner: string; tasks: Set<string>; checks?: Set<string>; timer?: ReturnType<typeof setTimeout>; told?: boolean }>();

  const event = (id: string): TaskNews["event"] | undefined => {
    const status = deps.task(id)?.status ?? "";
    return status === "done" && deps.answered?.(id) ? "answered" : EVENTS[status];
  };
  const started = (thread: AgentThreadView, id: string) => thread.messages.some(({ actions = [] }) =>
    actions.some(({ name, state, tasks }) => state === "done" && STARTS.includes(name) && tasks?.[0]?.id === id));

  /** Why the next automatic turn has to wait. */
  function held(owner: string, thread: AgentThreadView, tasks: readonly TaskNews[]): string | undefined {
    const { paused, turns, unlimited } = deps.agent(owner, thread.agent_id);
    if (paused) return "agent_paused";
    if (!turns && !unlimited) return "off";
    const openers = thread.messages.filter(({ role }) => role === "user");
    const typed = openers.filter(({ follow_up, schedule }) => !follow_up && !schedule).at(-1)?.seq ?? 0;
    const since = openers.filter(({ seq, follow_up }) => follow_up && seq > typed);
    if (unlimited) {
      // The server also takes what the person did in a task for something new.
      const told = new Set<string>();
      const tells = (news: readonly TaskNews[]) => news.filter(({ id, event: about }) => !told.has(`${id} ${about}`) && told.add(`${id} ${about}`)).length > 0;
      let stale = 0;
      for (const { follow_up } of since) stale = tells(follow_up?.tasks ?? []) ? 0 : stale + 1;
      if (stale >= IN_A_ROW && !tells(tasks)) return "loop";
      return deps.paused() ? "paused" : undefined;
    }
    if (since.length >= IN_A_ROW) return "in_a_row";
    const today = new Date().toISOString().slice(0, 10); // a UTC day, as every limit of an agent
    let day = 0;
    for (const [other, { agent_id, messages }] of deps.threads()) {
      if (other !== owner || agent_id !== thread.agent_id) continue;
      day += messages.filter(({ follow_up, created_at }) => follow_up && created_at.startsWith(today)).length;
    }
    if (day >= turns) return "day";
    return deps.paused() ? "paused" : undefined;
  }

  function look(thread: AgentThreadView, after = GATHER) {
    const waiting = news.get(thread);
    if (!waiting) return;
    clearTimeout(waiting.timer);
    waiting.timer = setTimeout(() => begin(thread), after);
  }

  function begin(thread: AgentThreadView) {
    const waiting = news.get(thread);
    if (!waiting) return;
    if (thread.messages.at(-1)?.state === "pending" || [...waiting.tasks].some((id) => deps.checking?.(id))) return look(thread);
    // What a person dealt with since is no news.
    const tasks = [...waiting.tasks].flatMap((id): TaskNews[] => {
      const task = deps.task(id);
      const about = event(id);
      return task && about ? [{ ...task, event: about }] : [];
    });
    // The checks the agent ran are news whatever the task does meanwhile.
    for (const id of waiting.checks ?? []) {
      const task = deps.task(id);
      if (task) tasks.push({ ...task, event: "checks" });
    }
    const reason = tasks.length ? held(waiting.owner, thread, tasks) : undefined;
    if (reason) {
      thread.follow_up = { waiting: tasks.length, held: reason };
      if (reason === "paused") look(thread, PAUSED);
      else if (!CHOSEN.includes(reason) && !waiting.told) {
        waiting.told = true;
        deps.waits(thread.id);
      }
      return deps.changed(thread);
    }
    news.delete(thread);
    delete thread.follow_up;
    if (!tasks.length || thread.archived) return deps.changed(thread);
    deps.start(waiting.owner, thread, { content: TEXT, follow_up: { tasks } }, ({ actions = [] }) => {
      // Work tells about a question itself.
      if (actions.some(({ name, state }) => state === "waiting" && name !== "answer_task")) deps.waits(thread.id);
    });
  }

  /** What a thread of the demo's start says that waits: the task its agent started last. */
  function seeded(owner: string, thread: AgentThreadView) {
    const task = thread.messages.flatMap(({ actions = [] }) => actions).filter(({ name }) => STARTS.includes(name)).at(-1)?.tasks?.[0]?.id;
    if (thread.follow_up && !news.has(thread) && task) news.set(thread, { owner, tasks: new Set([task]) });
  }

  return {
    /** Something about the task changed. */
    taskChanged(id: string) {
      const status = deps.task(id)?.status;
      const before = seen.get(id);
      if (!status || before === status) return;
      seen.set(id, status);
      if (!before || !event(id)) return;
      for (const [owner, thread] of deps.threads()) {
        if (thread.archived || !started(thread, id)) continue;
        const waiting = news.get(thread) ?? { owner, tasks: new Set<string>() };
        waiting.tasks.add(id);
        news.set(thread, waiting);
        deps.settled?.(thread);
        look(thread);
      }
    },
    /** The checks that the thread's agent ran on a task are finished. */
    checksEnded(owner: string, thread: AgentThreadView, id: string) {
      if (thread.archived) return;
      const waiting = news.get(thread) ?? { owner, tasks: new Set<string>() };
      (waiting.checks ??= new Set()).add(id);
      news.set(thread, waiting);
      deps.settled?.(thread);
      look(thread);
    },
    /** The person resumed an agent or changed its limits: what waited looks again. */
    rulesChanged(owner: string) {
      for (const [other, thread] of deps.threads()) if (other === owner) seeded(owner, thread);
      for (const [thread, waiting] of news) if (waiting.owner === owner) look(thread);
    },
    /** The person wrote: the count in a row starts again. */
    asked(thread: AgentThreadView) {
      const waiting = news.get(thread);
      if (waiting) waiting.told = false;
      look(thread);
    },
    /** The thread is gone. */
    drop(thread: AgentThreadView | undefined) {
      if (!thread) return;
      clearTimeout(news.get(thread)?.timer);
      news.delete(thread);
    },
    /** The news of a turn with each task as it is now; shown are those the reader still reaches. */
    describe({ tasks = [] }: TurnFollowUp, shown: ReadonlySet<string>): TurnFollowUp {
      const now = tasks.flatMap(({ id, event: about }): TaskNews[] => {
        const task = shown.has(id) ? deps.task(id) : undefined;
        return task ? [{ ...task, event: about }] : [];
      });
      return now.length ? { tasks: now } : {};
    },
  };
}

/** Why the demo agent judged a task done (its record is in mock.ts). */
export const CLOSED_REASON = "main is up to date and holds the four migrations of 1.3. Nothing was left to test.";

/** Why it judges a task done whose request was merged. */
const MERGED_REASON = "The merged request holds all that was asked for, and nothing is left to test or decide.";

/** What the demo agent says of the news. It only knows how each task stands. On Autopilot it tries to finish what is in review; below that it marks it done where the person lets it. */
export function composeMockNews(tasks: readonly TaskNews[], autopilot = false, asks: (id: string) => boolean = () => false, closes = false, ran: (id: string) => string = () => ""): MockReplyPlan {
  const says = ({ id, title, event: about }: TaskNews) => {
    switch (about) {
      case "review":
        if (asks(id)) return `**${title}** stopped, and Delta Agent did not close the question. Its card says why. You mark it done when you have what you need.`;
        if (autopilot) return `**${title}** is in review. I finish it myself when its checks passed and nothing else is missing. If not, its card says what is, and you decide.`;
        if (closes) return `**${title}** is in review. I read what came of it, and mark it done when all of it is there and merged. If not, the line below says what is missing.`;
        return `**${title}** is ready for your review. Its card leads with the next step, and you ask for changes there.`;
      case "answered":
        return answerNews(title);
      case "merged":
        if (closes) return `The request of **${title}** was merged. I compared the work with what you asked for: all of it is there, so I mark the task done. If something still blocks that, the line below says what.`;
        return `The request of **${title}** was merged. I compared the work with what you asked for: all of it is there, and nothing is left to test. Confirm below that the task is done.`;
      case "checks": {
        const results = ran(id);
        return `The checks of **${title}** are finished${results ? `: ${results}` : ""}. What each one printed is on the task's page.`;
      }
      case "failed":
        return `**${title}** failed. You can start it again on its card.`;
      default:
        return `**${title}** waits for an answer. This conversation does not settle it, so please answer on its card.`;
    }
  };
  const reviewed = autopilot || closes ? tasks.filter((task) => task.event === "review" && !asks(task.id)) : [];
  // After a merge the agent judges the task at every level: without the
  // permission its close_task becomes a card. One that is done needs nothing.
  const merged = tasks.filter((task) => task.event === "merged" && task.status === "review");
  const actions = [
    ...reviewed.map(({ id }) => (autopilot
      ? { name: "finish_task" as const, input: { task_id: id } }
      : { name: "close_task" as const, input: { task_id: id, reason: "All that was asked for is there, and nothing is left to test or decide." } })),
    ...merged.map(({ id }) => ({ name: "close_task" as const, input: { task_id: id, reason: MERGED_REASON } })),
  ];
  return {
    text: tasks.length === 1 ? says(tasks[0]) : tasks.map((task) => `- ${says(task)}`).join("\n"),
    ...(actions.length ? { actions } : {}),
  };
}

interface PlacedTask {
  task: AgentTaskRef;
  project: { id: string; name: string };
}

/** The demo's threads about tasks: a long one whose tasks wait far above its end, one whose tasks a usage limit stopped, one with every state a card has, one that went on as often as it may, one with a task the agent finished, one whose task had its request merged and waits for the word that it is done, one with a task to open a request for and one whose request was approved, one with a task it judged done, one it could not close and one it may only propose to close, one with a branch that was pushed and one that waits for that, one about the main checkout, and one with many tasks in several projects, all from turns further back than the page draws. */
export function seedTaskThreads(project: { id: string; name: string }, tasks: Record<"running" | "question" | "permission" | "review" | "failed", AgentTaskRef> & { finished?: AgentTaskRef; merged?: AgentTaskRef; requested?: { none: AgentTaskRef; approved: AgentTaskRef }; closed?: { done: AgentTaskRef; open: AgentTaskRef; proposed: AgentTaskRef }; pushed?: { done: AgentTaskRef; request: ActionRequest; sent: Record<string, unknown>; waiting: AgentTaskRef; shown: Record<string, unknown> }; decisions?: AgentAction[]; advice?: RequestAdvice; checkout?: { path: string } & Record<"refused" | "pull" | "cleanup", Pick<AgentAction, "title" | "input">>; limited?: AgentTaskRef[]; waiting?: PlacedTask[]; many?: PlacedTask[] }, agent?: string): AgentThreadView[] {
  const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const start = (id: string, turn: number, about: AgentTaskRef | undefined, minutes: number, where = project): AgentAction => ({
    id: `act_demo_${id}`, turn, name: "start_task", state: "done", title: about?.title ?? "",
    input: about ? { project_id: where.id, title: about.title } : {},
    project: about ? { ...where, access: "ok" } : { id: "prj_mock_vault", access: "no_access" },
    ...(about ? { tasks: [about] } : {}), created_at: at(minutes), updated_at: at(minutes),
  });
  const turn = (seq: number, minutes: number, content: string, reply: string, more: Partial<AgentMessage> = {}): AgentMessage[] => [
    { seq, turn: seq, role: "user", client_id: `demo:${seq}`, content, state: "completed", created_at: at(minutes), ...more },
    { seq: seq + 1, turn: seq, role: "assistant", content: reply, created_at: at(minutes) },
  ];
  const automatic = (seq: number, minutes: number, news: TaskNews[], more: Partial<AgentMessage> = {}) =>
    turn(seq, minutes, TEXT, composeMockNews(news).text, { client_id: `followup:${seq}`, follow_up: { tasks: news }, ...more });
  const { running, question, permission, review, failed, finished, merged, requested, closed, pushed, checkout, limited, waiting, many, decisions, advice } = tasks;
  const where = { project: { ...project, access: "ok" as const } };
  const thread = (id: string, title: string, minutes: number, messages: AgentMessage[]): AgentThreadView => ({
    id, title, archived: false, research: false, ...(agent ? { agent_id: agent } : {}), created_at: at(minutes), updated_at: messages.at(-1)?.created_at ?? at(minutes), last_activity_at: messages.at(-1)?.created_at ?? at(minutes), messages,
  });
  return [
    ...(waiting ? [thread("thr_demo_waiting", "Settle the open questions", 900, [
      ...turn(1, 900, "Start on these, each with another agent.", "They run. What they ask comes up above the message box.", {
        actions: waiting.map(({ task, project: where }, index) => start(`waiting_${index}`, 1, task, 900, where)),
      }),
      ...Array.from({ length: LONG }, (_, index) => turn(3 + index * 2, 890 - index * 10,
        `What is left for step ${index + 1}?`, `Step ${index + 1} needs its notes and one more look at the tests.`)).flat(),
    ])] : []),
    ...(limited ? [thread("thr_demo_limits", "Export and thumbnails", 40, turn(1, 40, "Start on the export and the thumbnails.",
      "They run. I tell you here when one is ready.", { actions: limited.map((task, index) => start(`limited_${index}`, 1, task, 40)) }))] : []),
    thread("thr_demo_tasks", "Work for the next release", 130, [
      ...turn(1, 130, "Start on what the release still needs.", "I started six tasks. Each has a card below: it shows how the task goes, and you answer and approve there.", {
        actions: [running, question, permission, review, failed, undefined].map((about, index) => start(String(index + 1), 1, about, 130)),
      }),
      ...automatic(3, 14, [{ ...review, event: "review" }, { ...failed, event: "failed" }]),
      ...automatic(5, 2, [{ ...permission, event: "question" }], advice ? { advice: [advice] } : {}),
    ]),
    ...(decisions?.length ? [thread("thr_demo_decisions", "What only you decide", 25, turn(1, 25, "What keeps the open tasks from going on?",
      "These wait for a decision that only you make. Each card shows what changes.", { actions: decisions }))] : []),
    {
      ...thread("thr_demo_overnight", "Flag refactor overnight", 600, [
        ...turn(1, 600, "Start on the flag refactor. I am back tomorrow.", "The task runs. I keep you posted here.", { actions: [start("night", 1, review, 600)] }),
        ...Array.from({ length: IN_A_ROW }, (_, index) => automatic(3 + index * 2, 500 - index * 90, [{ ...review, event: index % 2 ? "review" : "question" }])).flat(),
      ]),
      follow_up: { waiting: 1, held: "in_a_row" },
    },
    ...(finished ? [thread("thr_demo_finished", "Flaky billing test", 300, [
      ...turn(1, 300, "Fix the flaky billing test, and finish it when the checks pass.", "The task runs. When it is in review and nothing is missing, I merge it and mark it done.", {
        actions: [start("billing", 1, finished, 300)],
      }),
      ...turn(3, 72, TEXT, composeMockNews([{ ...finished, status: "review", event: "review" }], true).text, {
        client_id: "followup:3", follow_up: { tasks: [{ ...finished, event: "review" }] },
        actions: [{ ...start("finished", 3, finished, 72), name: "finish_task", input: { task_id: finished.id } }],
      }),
    ])] : []),
    ...(merged ? [thread("thr_demo_merged", "Document the callback errors", 28, [
      ...turn(1, 28, "Document the typed errors of the callback and open a merge request.", "The task runs. I tell you here when it is ready.", { actions: [start("docs", 1, merged, 28)] }),
      ...automatic(3, 9, [{ ...merged, event: "review" }]),
      ...automatic(5, 5, [{ ...merged, event: "merged" }], {
        actions: [{ ...start("merged_close", 5, merged, 5), name: "close_task", state: "waiting", approval: "closing", input: { task_id: merged.id, reason: MERGED_REASON } }],
      }),
    ])] : []),
    ...(requested ? [thread("thr_demo_requests", "Timeouts and webhook retries", 140, [
      ...turn(1, 140, "End slow upstream calls after 5 seconds, and retry webhooks that failed.", "Both tasks run. Each card tells you what is next with its merge request.", {
        actions: [start("requested_none", 1, requested.none, 140), start("requested_approved", 1, requested.approved, 140)],
      }),
      ...automatic(3, 16, [{ ...requested.none, event: "review" }, { ...requested.approved, event: "review" }]),
    ])] : []),
    ...(closed ? [thread("thr_demo_closed", "Clean up after the 1.3 release", 260, [
      ...turn(1, 260, "Pull main and look whether every migration of 1.3 is in it. Start on the flag refactor too. Close what is done.", "Both tasks run. I read what comes of them and mark one done when nothing is left.", {
        actions: [start("pulled", 1, closed.done, 260), start("refactor", 1, closed.open, 260)],
      }),
      ...turn(3, 48, TEXT, `**${closed.done.title}** is done: main is up to date and holds all four migrations, so I closed it. **${closed.open.title}** stays open: it asks for a secret, and its work is not merged yet.`, {
        client_id: "followup:3", follow_up: { tasks: [{ ...closed.done, event: "review" }, { ...closed.open, event: "review" }] },
        actions: [
          { ...start("closed", 3, closed.done, 48), name: "close_task", input: { task_id: closed.done.id, reason: CLOSED_REASON } },
          {
            ...start("not_closed", 3, closed.open, 48), name: "close_task", state: "failed",
            input: { task_id: closed.open.id, reason: "The flags are parsed by pflag and every command keeps its error text." },
            error: "it stays open: a request for a secret waits for the person; its commits are not merged, and it has no merged request",
          },
        ],
      }),
      ...turn(5, 20, "Is the comparison of rate limiters done as well?", "Yes. It names one library with the reasons, and it changed no code. You started that task yourself, so you decide.", {
        actions: [{
          ...start("propose_close", 5, closed.proposed, 20), name: "close_task", state: "waiting", approval: "closing",
          input: { task_id: closed.proposed.id, reason: "It compares the three libraries you named and recommends one. Nothing is left to decide in it." },
        }],
      }),
    ])] : []),
    ...(pushed ? [thread("thr_demo_pushed", "Branches to the Git host", 90, [
      ...turn(1, 90, "Push the billing fix and open a pull request for it.", "It is on the Git host, with a pull request. Nothing is merged.", {
        actions: [{ ...start("pushed", 1, pushed.done, 90), name: "push_task", approval: "pushing", input: {
          task_id: pushed.done.id, title: pushed.done.title, shown: pushed.sent, description: "Each invoice is counted once, also when its payment arrives twice.\n\n- A test covers the double payment.",
        }, request: pushed.request }],
      }),
      ...turn(3, 12, "Push the timeouts too, as a draft: nobody tried them on the real services yet.", "The card below shows what goes out. It waits for you.", {
        actions: [{
          ...start("propose_push", 3, pushed.waiting, 12), name: "push_task", state: "waiting", approval: "pushing",
          input: {
            task_id: pushed.waiting.id, title: pushed.waiting.title, draft: true, shown: pushed.shown,
            description: "Every call to an upstream service ends after 5 seconds, and the caller gets a clear error.\n\n**Still open:** a check against the real services.",
          },
        }],
      }),
    ])] : []),
    ...(checkout ? [thread("thr_demo_checkout", "Local main after the merge", 55, [
      ...turn(1, 55, "The export retries are merged. Bring main up to date.", "It did not go through: there are changes in the folder that are not committed. Commit them or put them aside, and ask me again. Nothing was changed.", {
        actions: [{ ...start("pull_refused", 1, undefined, 55), ...checkout.refused, ...where, name: "pull_branch", state: "failed", error: `nothing was pulled in ${checkout.path}: it has uncommitted changes in 1 file(s): README.md` }],
      }),
      ...turn(3, 9, "Committed. Again, and clean up what is merged.", "The two cards below show what changes. They wait for you.", {
        actions: [
          { ...start("pull", 3, undefined, 9), ...checkout.pull, ...where, name: "pull_branch", state: "waiting", approval: "pulling" },
          { ...start("clean_up", 3, undefined, 9), ...checkout.cleanup, ...where, name: "clean_up_branches", state: "waiting", approval: "cleaning" },
        ],
      }),
    ])] : []),
    // Last: a task belongs to the first thread that started it.
    ...(many ? [thread("thr_demo_many", "Everything for 1.4", 1200, [
      ...turn(1, 1200, "Start on all that 1.4 still needs, in every project.", "They run. You see each of them beside this conversation.", {
        actions: many.map(({ task, project: where }, index) => start(`many_${index}`, 1, task, 1200, where)),
      }),
      ...Array.from({ length: LONG }, (_, index) => turn(3 + index * 2, 1190 - index * 10,
        `What does step ${index + 1} of 1.4 need?`, `Step ${index + 1} needs its release note and a look at the tests.`)).flat(),
    ])] : []),
  ];
}
