import type { MockTaskDecision } from "./mockTaskDecisions";
import { sentHistory } from "./agentChat";
import type { AgentMessage, AgentThreadView, ChatRun, TurnResearch } from "./api";
import { demoCodeQuestion } from "./mockCodeQuestions";
import type { MockAction } from "./mockIssueActions";
import type { MockBakeOffAction } from "./mockBakeOffActions";
import type { MockCheckAction } from "./mockCheckActions";
import type { MockCheckoutAction } from "./mockCheckoutActions";
import type { MockAutomationAction } from "./mockAutomationActions";
import type { MockTaskAction } from "./mockTaskActions";
import type { MockNoteAction } from "./mockAgentNotes";
import { demoPlan, demoPlanChange } from "./mockPlanDemo";
import type { MockReplyPlan } from "./mockThreads";

/*
 * The demo agent's answers (npm run dev:mock). Made up, and chosen to show
 * what the chat has to handle: a clarifying question with answers to pick,
 * a table wider than a phone, sources, code, a long reply, and each way a
 * turn can fail. Type one of the words below into a demo thread:
 *
 *   brainstorm / ideas   a clarifying question, then a shortlist with sources
 *   report               a report with a wide table
 *   analyse / analyze    an analysis with a quote and code
 *   to memory            a memory that waits for approval
 *   update the template  a template change that waits, with its difference
 *   recommend            recommended work, each with a "Done when:" line
 *                        (File in Work turns them into issue drafts)
 *   create an issue      an issue in Work, or a card to approve first when the
 *                        agent asks first or web research is on
 *   waiting for me       what waits on you, with a link to that page
 *   subscription left    what is left of each limit and when it resets
 *   triage the inbox     accepts, edits, merges and dismisses triage issues
 *   sub-issues           an issue with ordered sub-issues, as one change
 *   draft a plan         a plan as an outline to edit and approve; with "project"
 *                        for a new one in a new folder, with "clone" from a
 *                        repository ("missing" makes the clone fail)
 *   change the plan      the plan that waits, with one item more
 *   update the tracker   edits and comments on an issue linked to GitHub, which
 *                        waits unless the agent is on Autopilot
 *   cancel ATL-22        gives up an issue; "reopen ATL-24" opens a closed one:
 *                        always a card, at every level
 *   assign ATL-22        makes it yours, "unassign ATL-14" nobody's
 *   save a view          a filtered view of the project's issues
 *   create a project     a project in a new folder; with "folder" from one that
 *                        is there, with "clone" from a repository ("missing"
 *                        in the text makes the clone fail)
 *   in the code          a question about the code, which a task answers that
 *                        only reads; "hard" asks for a stronger model, "next
 *                        question" goes on in the task that answered before
 *   start work           a task for an issue, ATL-23 unless the text names another
 *                        ("start work on ATL-15"); on Manage it asks once three
 *                        tasks are open
 *   change the file      a task without an issue: the agent writes no file itself
 *   steer the tasks      a reply to a task, a task started again, one stopped and
 *                        another order for the queue
 *   stop everything      pauses the project and stops its tasks: on a card,
 *                        or at once on Autopilot
 *   answer the question  picks an option in the question of a task; with "own
 *                        words" an answer that waits, as the agent wrote it
 *   push the branch      the branch of a task goes to the Git host with a pull
 *                        request: on a card, or by itself where the person
 *                        allows that; "draft" for a draft, "refactor" for a
 *                        task whose branch cannot go out yet
 *   run the checks       the project's checks run on a task in review; the chat goes
 *                        on by itself when they are finished
 *   run this every Monday
 *                        a schedule on a card, with its next runs; also "every
 *                        weekday at 8:30" and "every day"
 *   move the schedule    another time for a schedule: always a card; "resume the
 *                        schedule" too, "pause the schedule" and "run the
 *                        schedule" follow the agent's level
 *   make a trigger       a trigger on a card; its secret stays out of the chat
 *   propose a check      a new check, with "change the check" another command for
 *                        lint: always a card, and only for an admin
 *   make a rubric        a rubric for the project
 *   remember ...         a note with the rest of the text; with "project" about
 *                        the agent's project, with "task" one that waits
 *                        because the reply read a task
 *   long                 a long reply that streams slowly
 *   fail                 the provider fails half way
 *   limit                the usage limit stops the turn
 *   sign in              Claude Code is not signed in
 *
 * With web research on, any other text gets an answer that cites two pages;
 * "slow site" adds one that failed, "search down" a search that failed, and
 * an address on this machine or a private network is refused.
 */

const brainstormAsk = `Happy to brainstorm this. Three directions to start from:

1. **Small experiment first.** Pick one team, run it for two weeks, measure one thing.
2. **Borrow a ritual.** Fold it into a meeting people already attend.
3. **Make it visible.** A shared board that shows progress without a status meeting.

Who is this mainly for?

- A small team trying it out
- A whole department
- Customers outside the company`;

const brainstormFollow = (answer: string) => `Thanks, that narrows it down. For **${answer.replace(/[*_`[\]]/g, "").slice(0, 80)}**, this is the shortlist I would start with:

| Idea | Effort | Why it fits |
| --- | --- | --- |
| Two-week pilot with one metric | Low | Cheap to stop, easy to compare |
| Friday demo slot | Low | Uses a meeting that already exists |
| Shared progress board | Medium | Replaces status updates |
| Monthly retro on the pilot | Low | Keeps what works, drops the rest |

A good next step is to write the one metric down before the pilot starts, so nobody argues about success afterwards. The [pilot planning checklist](https://example.com/guides/pilot-checklist) and the [retro formats overview](https://example.org/retros) are useful starting points.

Want me to turn this into a one-page plan?`;

const report = `## Summary

Response times improved in every region this quarter, with the largest gain in the north. Two items need attention before the next review.

## Findings

| Region | Requests | Median response | 95th percentile | Change vs. last quarter | Owner | Notes |
| --- | ---: | ---: | ---: | ---: | --- | --- |
| North | 48,200 | 1.2 s | 3.9 s | −18% | Team Aurora | New cache in front of search |
| South | 31,050 | 1.6 s | 4.8 s | −6% | Team Delta | Index rebuild still pending |
| East | 27,400 | 1.4 s | 4.1 s | −9% | Team Harbor | Fewer retries after the timeout change |
| West | 12,900 | 2.1 s | 6.3 s | −2% | Team Summit | Slowest region; see risks |

## Risks

- **West** stays above the 2 s target. The index rebuild planned for next month should close most of the gap.
- **South** depends on the same rebuild.

> Figures are illustrative demo data.

## Next steps

1. Schedule the index rebuild.
2. Re-measure two weeks after it lands.`;

const analysis = `Here is what stands out.

**The pattern.** Most of the drop happens in the first week, then it flattens. That usually means the first step asks for too much at once.

> “I wasn't sure what to fill in, so I came back later.” (demo interview note)

**A quick way to check it:** count how many people stop at each step.

\`\`\`sql
select step, count(*) as people
from demo_signup_events
group by step
order by step;
\`\`\`

**What I would try:** move the optional fields after the first success, then compare the first-week numbers again.`;

const recommended = `From what you describe, I would take on three pieces of work, in this order:

1. **Retry failed photo uploads.** Uploads on a weak connection fail silently and people re-take the photo.
   - Done when: an upload that loses its connection retries three times and only then shows an error.
2. **Show upload progress on the review screen.** People cannot tell whether a large album is still sending.
   - Done when: the review screen shows progress per photo while it uploads.
3. **Keep the last upload error for support.**
   - Done when: support can see the last error and its time for a given account.

Want me to go deeper on any of these?`;

const long = Array.from({ length: 14 }, (_, index) =>
  `### Part ${index + 1}\n\nThis is paragraph ${index + 1} of a deliberately long demo answer. It keeps streaming so you can scroll up while it grows, come back to the bottom, switch to Work and return to the same place in the thread. Nothing here is real data.`,
).join("\n\n");

const short = (content: string) => {
  const topic = content.replace(/\s+/g, " ").trim().slice(0, 120);
  return `Here is a short first answer about “${topic}”.

- Start from what you already know works.
- Write down the one question that would change your mind.
- Ask me to brainstorm, draft a report or analyse it further.

What would you like to do next?

- Brainstorm options
- Draft a short report
- Analyse the risks`;
};

const createIssue = /(create|open|file|make) (an |the )?issue/;
const issueReply = "Uploads that lose their connection fail without a word, so I asked for one issue in Work that covers the retry and the message. It lands in triage; nothing starts from it.";
const demoIssue: MockAction = {
  name: "create_issue",
  input: {
    title: "Retry failed photo uploads",
    description: "Uploads on a weak connection fail silently and people take the photo again.\n\n**Done when:** an upload that loses its connection retries three times and only then shows an error.",
    priority: "high",
    labels: ["uploads"],
  },
};

const triageReply = "Three proposals were waiting. The flaky retry test is real, so it goes to Todo with a clearer title. The cookie belongs to the callback work that is open already, so I merged it there. The lint timeout has not come back since, so I dismissed it. You can undo each of these here.";
const triageInbox: MockAction[] = [
  { name: "update_issue", input: { issue: "ATL-27", title: "Make the retry test pass under -race", priority: "medium", labels: ["tests"] } },
  { name: "triage_issue", input: { issue: "ATL-27", decision: "accept", to: "todo" } },
  { name: "triage_issue", input: { issue: "ATL-28", decision: "merge", into: "ATL-14" } },
  { name: "triage_issue", input: { issue: "ATL-29", decision: "dismiss" } },
];

const planReply = "Here is the export as one issue with three steps in order. Each step waits for the one before it, and nothing starts until you start it.";
const planWithSteps: MockAction = {
  name: "create_issue",
  input: {
    title: "Export reports as PDF",
    description: "People copy reports into a document by hand to share them.\n\n**Done when:** a report downloads as a PDF that looks like the page.",
    priority: "high", labels: ["reports"], status: "backlog", blocked_by: ["ATL-26"],
    sub_issues: [
      { title: "Choose how to render the PDF", description: "Compare printing the page with a separate layout.\n\n**Done when:** the choice and its reason are written down.", priority: "high" },
      { title: "Render a report to PDF", description: "**Done when:** a report with a wide table fits the page.", priority: "high", labels: ["reports"], blocked_by: [1] },
      { title: "Add Download to the report page", priority: "medium", blocked_by: [2] },
    ],
  },
};

const trackerReply = "The session move is linked to GitHub, so both changes reach people outside this app: a new priority and a note about the refresh.";
const trackerChanges: MockAction[] = [
  { name: "update_issue", input: { issue: "ATL-17", priority: "urgent", description: "Sessions are lost on every restart. Keep them in Redis and refresh them while someone is active.\n\n**Done when:** a restart keeps everyone signed in.", after: "ATL-14" } },
  { name: "comment_issue", input: { issue: "ATL-17", comment: "The refresh interval is settled: **12 hours**, well under the eviction window." } },
];

const createProject = /(create|start|make|set up) (a |the |another )?(new )?project|clone /;

const draftPlan = /(draft|make|write|create) (a |the |me a )?plan|into a plan/;
const changePlan = /(change|revise|adjust|update) (the|that|this) plan/;

/** A change of a project's settings; it waits on a card at every level. */
function demoSettings(text: string, project: string): MockReplyPlan {
  return {
    text: "I proposed the change. It happens when you accept it below. The permission mode is yours to change, under Work in the project's settings.",
    actions: [{ name: "change_project_settings", input: {
      project_id: project,
      changes: text.includes("archive")
        ? [{ field: "archived", to: true }]
        : [{ field: "description", to: "The atlas service, its command line and their documentation." }, { field: "modules.bake_offs", to: false }],
    } }],
  };
}

/** Protected branches: a card at every level, for an admin only. */
function demoProtected(text: string, project: string): MockReplyPlan {
  const remove = /\b(unprotect|stop protecting|remove|take off)\b/.test(text);
  return {
    text: "I proposed the change to the protected branches. Only you can accept it, below, whatever my level is.",
    actions: [{ name: "change_protected_branches", input: remove
      ? { project_id: project, remove: ["production"], reason: "Releases no longer go through production." }
      : { project_id: project, add: ["stable"], reason: "Releases are cut from stable now, so nothing should land there without you." } }],
  };
}

/** What a task waits for the person to decide: a card at every level. */
function demoDecision(text: string, { mode, limited, spend, criterion }: NonNullable<DemoTasks["decide"]>): MockReplyPlan | undefined {
  const ask = (action: MockTaskDecision): MockReplyPlan => ({ text: "I proposed it below. Nothing happens until you accept it, whatever my level is.", actions: [action] });
  if (/permission mode/.test(text) && !text.includes("project") && mode) return ask({ name: "change_task_permission", input: { task_id: mode, to: "edit", reason: "The checklist has to be written to a file, and this task may only read." } });
  if (/switch.*subscription/.test(text) && limited) return ask({ name: "switch_subscription", input: { task_id: limited, reason: "ChatGPT resets in three days, and the release needs the export before that." } });
  if (/(lift|past).*(pause|limit)/.test(text) && spend) return ask({ name: "lift_spend_pause", input: { task_id: spend, reason: "Half of the oldest year is left, which should cost less than what it spent so far." } });
  if (/confirm.*criterion/.test(text) && criterion) return ask({ name: "confirm_criterion", input: { task_id: criterion, criterion: 3, evidence: "The diff touches only cmd/ and the flag tests, which is what the brief asks for." } });
  return undefined;
}

/** A secret or a connection: the person types its value on the card. */
function demoCredential(text: string, project: string): MockReplyPlan {
  if (/\bsecret\b/.test(text)) {
    return {
      text: "I proposed the secret. You type its value on the card; I never see it.",
      actions: [{ name: "save_secret", input: text.includes("shared")
        ? { name: "RELEASE_TOKEN", description: "Publishes a release to the package registry.", scope: "projects", projects: [project], reason: "The release task stops at publishing: no token reaches it." }
        : { project_id: project, name: "DEPLOY_TOKEN", description: "Deploys the service to staging.", always_ask: true, reason: "The deploy script asks for DEPLOY_TOKEN and this project has none." } }],
    };
  }
  return {
    text: "I proposed the connection. The card shows what it runs or calls and which projects get it; you type the token there.",
    actions: [{ name: "save_connection", input: /\b(change|update|move)\b/.test(text)
      ? { connection_id: "con_mock_github", args: ["-y", "github-mcp@3"], reason: "The package it runs now gets no more updates." }
      : { name: "tracker", kind: "mcp", transport: "stdio", command: "npx", args: ["-y", "tracker-mcp@2", "--workspace", "Atlas team"], values: ["TRACKER_TOKEN"],
          description: "Reads tickets from the tracker.", scope: "projects", projects: [project], reason: "Tasks need the tickets they are asked to fix." } }],
  };
}

/** Deleting: a card at every level, with what goes and what is not merged. */
function demoDelete(text: string, project: string, { tasks, issues = [], empty }: NonNullable<DemoTasks["deletable"]>): MockReplyPlan {
  if (text.includes("project")) {
    return {
      text: "I proposed deleting the project. Archiving would hide it and keep everything. Only you can accept this, below.",
      actions: [{ name: "delete_project", input: { project_id: empty ?? project, reason: "It was made to try something out and has no tasks." } }],
    };
  }
  const issue = text.includes("issue");
  return {
    text: `I proposed deleting ${issue ? "these issues. Cancelling them would keep them findable" : "these tasks"}. Only you can accept it, below, and you can take some off the list.`,
    actions: [{ name: issue ? "delete_issues" : "delete_tasks", input: { project_id: project, ids: issue ? issues : tasks?.() ?? [], reason: "They were filed twice by mistake, and nobody refers to them." } }],
  };
}

/** How far an agent goes, by its id: more freedom, or less with "restrict" or "pause". */
function demoRules(text: string): MockReplyPlan {
  const agent = /\btag_[a-z0-9_]+/i.exec(text)?.[0] ?? "builtin";
  const input = /\bresume\b/.test(text) ? { paused: false, reason: "You asked me to start it again." }
    : /\bpause\b/.test(text) ? { paused: true, reason: "You want it to stop until you have looked at its work." }
      : /restrict|less|ask first/.test(text) ? { autonomy: "ask" as const, reason: "You want to see every change before it happens." }
        : { autonomy: "autopilot" as const, close_tasks: true, limits: { tasks_per_day: 40 }, reason: "You approved every task I proposed this week, so the cards only slow you down." };
  return {
    text: "I proposed the change. Only you can accept it, below, whatever my level is.",
    actions: [{ name: "change_agent_rules", input: { agent, ...input } }],
  };
}

function demoPermissions(project: string): MockReplyPlan {
  return {
    text: "I proposed what tasks of this project may do without asking. An admin accepts it below.",
    actions: [{ name: "change_project_permissions", input: { project_id: project, permission_mode: "full", close_merged_tasks: true, reason: "The tasks of this project stop for every test run." } }],
  };
}

function demoRule(project: string): MockReplyPlan {
  return {
    text: "I proposed a rule for the test command. An admin accepts it below.",
    actions: [{ name: "change_dialog_rule", input: { project_id: project, to: { kind: "command", match: "prefix", pattern: "go test", enabled: true }, reason: "You allowed this command nine times today." } }],
  };
}

function demoLimit(project: string): MockReplyPlan {
  return {
    text: "I proposed a monthly limit for this project. It applies when you accept it below.",
    actions: [{ name: "change_spend_limits", input: { project_id: project, changes: [{ field: "monthly_limit_cents", to: 20000 }] } }],
  };
}

/** A project from what the text names: a clone, a folder that is there, or a new folder. */
function demoProject(text: string): MockReplyPlan {
  if (text.includes("clone")) {
    const name = text.includes("missing") ? "missing-notes" : "field-notes";
    return {
      text: "I asked for a new project from that repository. The clone goes on after this reply; nothing starts in the project.",
      actions: [{ name: "create_project", input: {
        start: "clone", name, description: "Notes and photos from the field, with the scripts that sort them.",
        folder: `/home/me/projects/${name}`, url: `https://github.com/example/${name}.git`, branch: "main", connection: "github",
      } }],
    };
  }
  if (text.includes("folder")) {
    return {
      text: "That folder has no project yet, so I asked to make it one. The folder stays as it is.",
      actions: [{ name: "create_project", input: { start: "existing_folder", name: "Trail maps", folder: "/home/me/src/trail-maps" } }],
    };
  }
  return {
    text: "A new project fits this better than the ones you have. I asked for one with an empty Git repository; nothing starts in it.",
    actions: [{ name: "create_project", input: {
      start: "new_folder", name: "Reading list", description: "A small site that keeps what we want to read next.",
      folder: "/home/me/projects/Reading-list",
    } }],
  };
}

/** The demo's tasks, as a reply needs them. */
interface DemoTasks {
  steer: readonly MockTaskAction[];
  /** Why an action cannot be done now, when it cannot. */
  refused(action: MockTaskAction): string | undefined;
  /** A task that asks an ordinary question. */
  asking?: { task: string; question: string };
  /** The project the demo agent acts in. */
  project: string;
  /** A task in review, for an agent to finish on Autopilot, or to close. */
  review?: string;
  /** A bake-off of the project that is ready to compare, and a contender to keep. */
  bakeOff?: { id: string; task: string };
  /** A check of the project, by its id. */
  check?: string;
  /** A task whose branch can go to the Git host. */
  push?: string;
  /** Tasks with something only the person decides. */
  decide?: Partial<Record<"mode" | "limited" | "spend" | "criterion", string>>;
  /** A schedule of the project that is on, and one that is paused. */
  schedule?: { on?: string; off?: string };
  /** What can be deleted: tasks, issues, and a project without tasks. */
  deletable?: { tasks?: () => string[]; issues?: string[]; empty?: string };
}

const startWork = /(start|begin|pick up) (the )?(work|task|issue)|start (on )?atl-\d+/;

/** A task for an issue, with what the chat adds to it. */
function demoStart(text: string, refused: DemoTasks["refused"]): MockReplyPlan {
  const issue = /atl-\d+/.exec(text)?.[0].toUpperCase() ?? "ATL-23";
  const why = refused({ name: "start_issue", input: { issue } });
  if (why) return { text: `I did not start ${issue}: ${why}.` };
  return {
    text: `This goes to a task for ${issue}. It gets the issue and what we settled here, because it cannot read this chat. Once it runs you find it in Work, and it comes back to you for review.`,
    actions: [{ name: "start_issue", input: {
      issue, difficulty: "normal", reason: "One clear change with its tests",
      brief: "Settled with the person:\n\n- Keep the public behaviour as it is.\n- Add a test for each case the issue names.",
    } }],
  };
}

const codeReply = "I cannot open files myself, so a task looks in the code for me. It only reads, and the answer appears on its card.";

const fileReply = "I do not change files myself, so this goes to a task. Its agent works in its own copy of the repository, and you review the result in Work.";
const fileTask: MockTaskAction = {
  name: "start_task",
  input: {
    title: "Explain the retry settings in the README",
    brief: "The README names `RETRY_MAX` and `RETRY_WAIT` without saying what they do.\n\n1. Add a short section “Retries” after “Configuration”.\n2. Give the default and the unit of each.\n\n**Done when:** both settings are explained and the defaults match the code.",
    difficulty: "small", reason: "One section of text", named: { effort: "medium" }, options: { worktree: true },
  },
};

const stopAllReply = "Stop everything pauses the project and stops its running tasks. Resuming it needs your approval.";

const steerReply = "I asked the flag refactor to keep the old names as aliases. I stopped the log task and started the toolchain task again. I also put the release checklist last in the queue.";

/** An answer to the question of a task's agent: one of its options, or the agent's own words. */
function demoAnswer(text: string, asking: DemoTasks["asking"]): MockReplyPlan {
  if (!asking) return { text: "None of my tasks asks a question now. A permission request is for you to decide, on the task's card." };
  const input = { task_id: asking.task, question_id: asking.question };
  return text.includes("own words")
    ? { text: "No option says quite that, so I wrote an answer. It waits for you below.", readsTask: true,
        actions: [{ name: "answer_task", input: { ...input, text: "Unit tests on every push, the race detector only at night" } }] }
    : { text: "You settled that here: the unit tests and the race detector. I picked those two.", readsTask: true,
        actions: [{ name: "answer_task", input: { ...input, options: [0, 1] } }] };
}

/** On Autopilot the agent tries to finish the task by itself; below it, it cannot. */
function demoFinish(id: string | undefined): MockReplyPlan {
  return id
    ? {
      text: "I finish a task myself only on Autopilot, only one I started, and only when nothing is missing. If a line about it follows here, it says how that went. If not, you approve the task on its card.",
      actions: [{ name: "finish_task", input: { task_id: id } }],
    }
    : { text: "None of my tasks is in review now." };
}

/** The agent judges a task done: by itself where the person allows that, else on a card, and not at all while something is open. */
function demoClose(id: string | undefined): MockReplyPlan {
  return id
    ? {
      text: "I judge that task to be done. Delta Agent checks that its work is merged and that nothing is open. The line below says how that went.", readsTask: true,
      actions: [{ name: "close_task", input: { task_id: id, reason: "All that was asked for is there, and nothing is left to test or decide." } }],
    }
    : { text: "None of my tasks is in review now." };
}

/** The branch of a task goes to the Git host: on a card, or by itself where the person allows that. */
function demoPush(id: string | undefined, draft: boolean): MockReplyPlan {
  return id
    ? {
      text: "I asked Delta Agent to push that branch and open a pull request for it. The line below says how that went, or what you decide first. Nothing is merged.",
      actions: [{ name: "push_task", input: {
        task_id: id, ...(draft ? { draft } : {}),
        description: "Every call to an upstream service ends after 5 seconds, and the caller gets a clear error.\n\n- The limit is one setting, `UPSTREAM_TIMEOUT`.\n- Unit tests cover a slow and a silent service." + (draft ? "\n\n**Still open:** a check against the real services." : ""),
      } }],
    }
    : { text: "None of my tasks has a branch to push." };
}

/** The main checkout: the person says pull, switch to a branch, or clean up. */
function demoCheckout(content: string): MockReplyPlan | undefined {
  const into = /\bswitch (?:the checkout )?(?:back )?to (?:the )?(?:branch )?([\w./-]*\w)/i.exec(content)?.[1];
  const action: MockCheckoutAction | undefined = into ? { name: "switch_branch", input: { branch: into } }
    : /\bclean ?up\b.*\b(branches|worktrees|merged)\b/i.test(content) ? { name: "clean_up_branches", input: {} }
    : /\bpull\b(?! requests?\b)/i.test(content) ? { name: "pull_branch", input: {} } : undefined;
  return action && { text: "I asked Delta Agent to do that, so it needs no task. The line below says how it went, or what you decide first.", actions: [action] };
}

/** Schedules and triggers: "run this every Monday" and what a person does with one later. */
function demoAutomation(content: string, { on, off }: NonNullable<DemoTasks["schedule"]>): MockReplyPlan | undefined {
  const act = (text: string, name: MockAutomationAction["name"], input: MockAutomationAction["input"]): MockReplyPlan => ({ text, actions: [{ name, input }] });
  const [, day, hour, minutes = "00"] = /\bevery (monday|tuesday|wednesday|thursday|friday|saturday|sunday|weekday|day)s?\b(?:.*?\bat (\d{1,2})(?::(\d{2}))?)?/i.exec(content) ?? [];
  if (day) {
    const short = day.toLowerCase().slice(0, 3);
    return act("I wrote it as a schedule. The card below shows when it runs, what it starts and with which options. Nothing runs before you accept it.", "save_schedule", {
      name: "Dependency check",
      prompt: "List the dependencies with a newer version or a known vulnerability. Update the ones with only a patch release, run the tests, and report what is left with a reason for each.",
      times: [`${(hour ?? "9").padStart(2, "0")}:${minutes}`],
      weekdays: /^weekday$/i.test(day) ? ["mon", "tue", "wed", "thu", "fri"] : /^day$/i.test(day) ? [] : [short],
      worktree: true,
    });
  }
  if (/\b(new|add|create|make) (a )?(new )?trigger\b/i.test(content)) {
    return act("I wrote it as a trigger. Accept it on the card below, and make its secret on the Automations page: that never goes through this chat.", "save_trigger", {
      name: "Broken build", prompt: "The build of {{payload.ref}} failed. Read {{payload.log_url}}, find the cause and fix it on a branch.", action: "task", min_interval_seconds: 600, worktree: true,
    });
  }
  const verb = /\b(pause|resume|run|move|change|edit) (?:the|that|this) schedule\b/i.exec(content)?.[1]?.toLowerCase();
  if (!verb) return undefined;
  const id = verb === "resume" ? off : on;
  if (!id) return { text: verb === "resume" ? "No schedule is paused in this project." : "There is no schedule in this project that I can do that with now." };
  if (verb === "pause") return act("I asked Delta Agent to pause that schedule. The line below says how that went, or what you decide first.", "pause_automation", { id });
  if (verb === "resume") return act("Resuming a schedule always waits for you. The card below shows when it would run next.", "resume_automation", { id });
  if (verb === "run") return act("I asked Delta Agent to run that schedule once. Its next runs stay as they are.", "run_automation", { id });
  return act("The card below shows the schedule as it is and as I propose it.", "save_schedule", { id, times: ["07:30"], weekdays: ["mon", "thu"] });
}

/** The project's checks on a task in review. */
function demoRunChecks(id: string | undefined): MockReplyPlan {
  return id
    ? { text: "I asked Delta Agent to run the checks of that task. I tell you here how they ended.", actions: [{ name: "run_checks", input: { task_id: id } }] }
    : { text: "None of my tasks is in review now, so there is nothing to check." };
}

const newBakeOff: MockBakeOffAction = {
  name: "create_bake_off",
  input: {
    title: "Fix the export of the last row", brief: "The export drops the last row. Done when a test covers it.",
    difficulty: "normal", reason: "One function and its test.",
    contenders: [{ model: "claude-sonnet-5-6" }, { model: "claude-opus-5-6" }],
  },
};

/** Which result to keep: the person decides on the card. */
function demoKeepBakeOff(ready: DemoTasks["bakeOff"]): MockReplyPlan {
  return ready
    ? {
        text: "I compared the contenders and recommend one of them. Nothing is stopped or deleted until you accept the card.", readsTask: true,
        actions: [{ name: "keep_bake_off", input: { bake_off_id: ready.id, task_id: ready.task, reason: "Its change does what the brief asks with the least code, and its checks passed." } }],
      }
    : { text: "No bake-off is ready to compare." };
}

const newCheck: MockCheckAction = {
  name: "propose_check",
  input: { name: "race", command: "set -e\ngo test -race ./...", timeout_seconds: 1_200, run_on_review: false },
};
const newRubric: MockCheckAction = {
  name: "save_rubric",
  input: {
    name: "Safe to release", description: "For work that goes into a release.",
    criteria: [{ text: "Every new setting is in the README" }, { text: "An old configuration still works" }, { text: "The changelog says what changes for people" }],
  },
};

/** The agent judges an issue done, with the same rules as for a task: "close issue ATL-14". */
function demoCloseIssue(issue: string): MockReplyPlan {
  return {
    text: `I compared **${issue}** with what its tasks delivered, and I judge it to be done. Delta Agent checks its tasks and sub-issues first. The line below says how that went.`, readsTask: true,
    actions: [{ name: "close_issue", input: { issue, reason: "Every point under “Done when” is there, and its work is merged. Nothing is left to test or decide." } }],
  };
}

/** Cancelling or reopening always waits on a card: "cancel issue ATL-14". */
function demoMove(verb: "cancel" | "reopen", issue: string): MockReplyPlan {
  return {
    text: `I asked to ${verb} **${issue}**. That always waits for you: see the card below.`,
    actions: [{ name: `${verb}_issue`, input: { issue, reason: verb === "cancel" ? "You said this is not wanted any more." : "You said this is still needed." } }],
  };
}

/** Sets or clears the assignee: "assign ATL-22", "unassign ATL-14". */
function demoAssign(assignee: "me" | "", issue: string): MockReplyPlan {
  return {
    text: assignee ? `I asked to assign **${issue}** to you.` : `I asked to clear the assignee of **${issue}**.`,
    actions: [{ name: "update_issue", input: { issue, assignee } }],
  };
}

const demoView: MockReplyPlan = {
  text: "I asked to save that filter as a view. Everyone in the project can open it on the Issues page.",
  actions: [{ name: "save_view", input: {
    name: "Urgent and unassigned", layout: "list", group_by: "priority", status: ["todo", "in_progress", "done"], priority: ["urgent", "high"],
    labels: ["api", "auth"], assignee: ["me", "none"], query: "session", show_closed: true,
  } }],
};
const demoMemory: MockReplyPlan = {
  text: "I wrote the decision down as a memory for this project. Read it on the card: later tasks are given it once you approve.",
  actions: [{ name: "save_memory", input: { content: "Money is stored as integer minor units with an ISO currency code, never as a float.", category: "decision" } }],
};

const demoTemplate: MockReplyPlan = {
  text: "I proposed one more line for that template. The card shows what changes.",
  actions: [{ name: "save_template", input: { line: "Say which checks you ran and what they printed." } }],
};

/** A note from what follows "remember", in the person's own words. */
function demoNote(content: string): MockReplyPlan {
  const said = content.replace(/\s+/g, " ").replace(/^.*?\bremember\b[\s:,]*(that )?/i, "").trim();
  const text = said ? said.charAt(0).toUpperCase() + said.slice(1) : "Short answers first, details only when I ask for them.";
  const note: MockNoteAction = { name: "save_note", input: { text } };
  if (/\bproject\b/i.test(content)) note.about = true;
  return {
    text: "Clear. That is worth keeping for our next conversations, so I asked to save it as a note.",
    actions: [note], ...(/\btasks?\b/i.test(content) ? { readsTask: true as const } : {}),
  };
}

const waitingReply = `Three things wait for you:

- **Question:** "Add rate limiting to the login route" asks which limit to use.
- **Review:** "Fix the flaky checkout test" has finished.
- **Assigned issue:** ATL-12, high priority.

[Open Waiting on me](/waiting-on-me)`;

const limitsReply = `| Subscription | Limit | Left | Resets |
| --- | --- | --- | --- |
| Claude | 5 hours | 38% | today 17:00 |
| Claude | Weekly | 71% | Monday 09:00 |
| Codex | Weekly | 12% | Friday 14:30 |`;

function lastReply(earlier: readonly AgentMessage[]): string {
  return sentHistory(earlier).at(-1)?.content ?? "";
}

export function composeMockReply(content: string, earlier: readonly AgentMessage[], tasks: DemoTasks): MockReplyPlan {
  const text = content.toLowerCase();
  if (/waiting (for|on) me/.test(text)) return { text: waitingReply };
  if (/subscription.*\bleft\b/.test(text)) return { text: limitsReply };
  const automation = demoAutomation(content, tasks.schedule ?? {});
  if (automation) return automation;
  if (/\b(in|about) the code\b/.test(text)) return { text: codeReply, actions: [demoCodeQuestion(content, earlier)] };
  if (/\brun (the |its |all )?checks?\b/.test(text)) return demoRunChecks(tasks.review);
  if (/(change|edit) (the|that|this) check/.test(text)) {
    return { text: "The card below shows the command as it is and as I propose it. It changes when you accept it.", actions: [{ name: "propose_check", input: { check_id: tasks.check, command: "golangci-lint run --timeout 5m ./..." } }] };
  }
  if (/(new|add|propose|create) (a )?(new )?check\b/.test(text)) {
    return { text: "The card below shows the exact command. Nothing runs before you accept it.", actions: [newCheck] };
  }
  if (/\b(which|keep)\b.*\bbake[- ]?off\b|\bbake[- ]?off\b.*\b(winner|keep|recommend)/.test(text)) return demoKeepBakeOff(tasks.bakeOff);
  if (/\bbake[- ]?off\b/.test(text)) return { text: "I asked for a bake-off of two models on the same brief. The card below shows what starts.", actions: [newBakeOff] };
  if (/\brubric\b/.test(text)) return { text: "I wrote a rubric for work that goes into a release. You confirm its criteria yourself, on each task.", actions: [newRubric] };
  if (startWork.test(text)) return demoStart(text, tasks.refused);
  if (/(change|write|edit|fix) (a|the|this) (file|readme)/.test(text)) return { text: fileReply, actions: [fileTask] };
  if (/answer (the|its|that) question/.test(text)) return demoAnswer(text, tasks.asking);
  if (/\bpush\b/.test(text)) return demoPush(text.includes("refactor") ? tasks.review : tasks.push, text.includes("draft"));
  const checkout = demoCheckout(content);
  if (checkout) return checkout;
  if (/finish (the|that|this|it)/.test(text)) return demoFinish(tasks.review);
  const closing = /\bclose (?:issue )?([a-z]+-\d+)\b/.exec(text)?.[1];
  if (closing) return demoCloseIssue(closing.toUpperCase());
  const [, verb, moved] = /\b(cancel|reopen) (?:issue )?([a-z]+-\d+)\b/.exec(text) ?? [];
  if (verb && moved) return demoMove(verb as "cancel" | "reopen", moved.toUpperCase());
  const [, un, whose] = /\b(un)?assign (?:issue )?([a-z]+-\d+)\b/.exec(text) ?? [];
  if (whose) return demoAssign(un ? "" : "me", whose.toUpperCase());
  if (/\bsave (a|the|this) view\b/.test(text)) return demoView;
  if (/(close|mark) (the|that|this|it)/.test(text)) return demoClose(tasks.review);
  if (text.includes("stop everything")) return { text: stopAllReply, actions: [{ name: "stop_all_tasks", input: { project_id: "prj_mock_atlas", reason: "something went wrong" } }] };
  if (text.includes("steer")) return { text: steerReply, actions: [...tasks.steer] };
  if (/\b(as a|to) memory\b/.test(text)) return demoMemory;
  if (/\b(change|update) (the|that|a) template\b/.test(text)) return demoTemplate;
  if (/\bremember\b/.test(text)) return demoNote(content);
  if (changePlan.test(text)) return demoPlanChange;
  if (draftPlan.test(text)) return demoPlan(text);
  if (createProject.test(text)) return demoProject(text);
  const decision = demoDecision(text, tasks.decide ?? {});
  if (decision) return decision;
  if (/protect/.test(text) && text.includes("branch")) return demoProtected(text, tasks.project);
  if (/\b(add|new|change|update|move) .*\b(secret|connection)\b/.test(text)) return demoCredential(text, tasks.project);
  if (/\bdelete\b.*\b(tasks?|issues?|project)\b/.test(text)) return demoDelete(text, tasks.project, tasks.deletable ?? {});
  if (/(your|agent'?s?) (level|limits)|autopilot|(pause|resume|restrict) (yourself|the agent|tag_)/.test(text)) return demoRules(text);
  if (/permission mode|project permissions/.test(text)) return demoPermissions(tasks.project);
  if (/(dialog|auto-?answer|permission) rule/.test(text)) return demoRule(tasks.project);
  if (/spend limit|monthly limit/.test(text)) return demoLimit(tasks.project);
  if (/(rename|archive) (the |this )?project|project settings/.test(text)) return demoSettings(text, tasks.project);
  if (createIssue.test(text)) return { text: issueReply, actions: [demoIssue] };
  if (text.includes("triage")) return { text: triageReply, actions: triageInbox };
  if (text.includes("sub-issues")) return { text: planReply, actions: [planWithSteps] };
  if (text.includes("tracker")) return { text: trackerReply, actions: trackerChanges };
  if (text.includes("sign in")) return { text: "", failure: "credentials_unavailable", delayMs: 600 };
  if (text.includes("turned off")) return { text: "", failure: "provider_disabled", delayMs: 600 };
  if (text.includes("sandbox")) return { text: "", failure: "isolation_unavailable", delayMs: 600 };
  if (text.includes("limit")) return { text: "", failure: "usage_exhausted", delayMs: 600 };
  if (text.includes("fail")) return { text: report, failure: "provider_failed", failAfter: 12 };
  if (text.includes("long")) return { text: long, chunkMs: 120 };
  if (lastReply(earlier) === brainstormAsk) return { text: brainstormFollow(content) };
  if (/brainstorm|ideas/.test(text)) return { text: brainstormAsk };
  if (text.includes("report")) return { text: report };
  if (/analy[sz]/.test(text)) return { text: analysis };
  if (text.includes("recommend")) return { text: recommended };
  return { text: short(content) };
}

/** The demo's web research: made-up pages on reserved example hosts. */
export function composeMockResearch(content: string, kind?: string): MockReplyPlan {
  const text = content.toLowerCase();
  const local = /(?:https?:\/\/)?((?:localhost|127\.\d+\.\d+\.\d+|192\.168\.\d+\.\d+|10\.\d+\.\d+\.\d+)(?::\d+)?)(\/\S*)?/.exec(text);
  if (local) {
    return {
      text: "I could not read that address: it is on this machine or a private network, and web research only opens public pages. Paste the text here if you want me to work with it.",
      research: { pages: [{ url: `http://${local[1]}${local[2] ?? "/"}`, state: "refused", reason: "private_address" }] },
    };
  }
  if (kind === "codex") {
    return {
      text: "I cannot search the web from this chat, so this answer comes from what I already know. Give me the address of a page and I will read it.",
      research: { problem: "search_unavailable" },
    };
  }
  if (text.includes("search down")) {
    return {
      text: "The web search failed, so this answer comes from what I already know and may be out of date. Ask again in a moment for current sources.",
      research: { problem: "search_failed" },
    };
  }
  const research: TurnResearch = {
    queries: ["neighbourhood library opening hours survey", "library evening opening pilot results"],
    pages: [
      { url: "https://example.com/guides/library-hours", state: "read" },
      { url: "https://example.org/pilots/evening-opening", state: "read", truncated: true },
    ],
  };
  if (text.includes("slow site")) research.pages?.push({ url: "https://slow.example.net/report", state: "failed", reason: "timeout" });
  return {
    text: `Evening opening is what visitors ask for most: in the survey, 6 out of 10 want at least one late day ([Library hours guide](https://example.com/guides/library-hours)). A pilot with two late evenings raised visits by about a tenth ([Evening opening pilot](https://example.org/pilots/evening-opening)).

Both pages describe small towns, so treat the numbers as a direction. A related overview is the [opening hours toolkit](https://example.net/toolkit).`,
    research,
    ...(/\bremember\b/.test(text) ? { actions: demoNote(content).actions } : draftPlan.test(text) ? { actions: demoPlan(text).actions } : createIssue.test(text) ? { actions: [demoIssue] } : {}),
  };
}

const HOUR = 60 * 60 * 1000;

function seeded(
  id: string,
  title: string,
  hoursAgo: number,
  pairs: [string, string][],
  archived = false,
  /** What an exchange ran on; none for one from before that was kept. */
  runOf: (index: number) => ChatRun | undefined = () => undefined,
): AgentThreadView {
  const start = Date.now() - hoursAgo * HOUR;
  const messages: AgentMessage[] = [];
  pairs.forEach(([question, answer], index) => {
    const at = new Date(start + index * 4 * 60 * 1000).toISOString();
    const seq = messages.length + 1;
    const run = runOf(index);
    messages.push({ seq, turn: seq, role: "user", client_id: `${id}-${seq}`, content: question, state: "completed", created_at: at, ...(run ? { run } : {}) });
    messages.push({ seq: seq + 1, turn: seq, role: "assistant", content: answer, created_at: at });
  });
  const updated = messages.at(-1)?.created_at ?? new Date(start).toISOString();
  return {
    id, title, archived, research: false,
    created_at: new Date(start).toISOString(), updated_at: updated, last_activity_at: updated, messages,
  };
}

/** The demo's starting threads: a long one, a report and an archived one. */
export function seedMockThreads(): AgentThreadView[] {
  const notes = Array.from({ length: 45 }, (_, index): [string, string] => [
    `Note ${index + 1}: what should the next planning session cover?`,
    `Point ${index + 1}: keep the agenda to three items, name an owner for each, and close with the one decision the session must make.`,
  ]);
  const ran = (model: string, effort?: string): ChatRun => ({ kind: "claude", account: "default", account_label: "Default", model, ...(effort ? { effort } : {}) });
  return [
    seeded("thr_demo_planning", "Quarterly planning notes", 30, notes, false, (index) => (index < 43 ? undefined : ran("claude-sonnet-5-6"))),
    // One reply the person has not seen yet.
    { ...seeded("thr_demo_report", "Response time report", 52, [["Draft a short report on response times by region", report]]), unread: true },
    seeded("thr_demo_uploads", "Photo upload follow-ups", 6, [["Recommend what to fix first in photo uploads", recommended]], false, () => ran("claude-opus-5-6", "high")),
    seeded("thr_demo_archive", "Old onboarding checklist", 200, [["What belongs in an onboarding checklist?", short("onboarding checklist")]], true),
  ];
}
