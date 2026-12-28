import type { AgentMessage, AgentPlan, AgentThreadView, IssueDetail, PlanItem, PlanProject } from "./api";
import type { MockReplyPlan } from "./mockThreads";

/* The plans of the demo (mockAgentPlans.ts): what a reply drafts, and two threads that have one. */

const parent: AgentPlan["parent"] = {
  title: "Make photo uploads survive a weak connection",
  description: "Uploads that lose their connection fail without a word, and people take the photo again.\n\n**Done when:** nobody has to take a photo twice because of the connection.",
  priority: 2, labels: ["uploads"],
};

const items: PlanItem[] = [
  { id: "measure", title: "Count the uploads that fail", description: "Record each upload that ends without an answer, with the reason.\n\n**Done when:** a day of failures can be read by reason.", priority: 2, labels: ["uploads"], blocked_by: [], difficulty: "small", reason: "One counter and its test" },
  { id: "retry", title: "Retry an upload that lost its connection", description: "Try again three times, with a longer wait each time, and send no part twice.\n\n**Done when:** an upload survives a lost connection of a minute, and a test shows it.", priority: 2, labels: ["uploads"], blocked_by: ["measure"], difficulty: "hard", reason: "Half-sent files and retries that overlap" },
  { id: "progress", title: "Show the progress per photo", description: "**Done when:** the review screen shows which photos are still on their way.", priority: 3, labels: [], blocked_by: ["retry"], difficulty: "normal", reason: "One screen with live state" },
  { id: "support", title: "Keep the last upload error for support", description: "**Done when:** support sees the last error of an account and when it happened.", priority: 4, labels: ["support"], blocked_by: ["measure"], difficulty: "small", reason: "One field and where it shows" },
];

const siteItems: PlanItem[] = [
  { id: "layout", title: "Lay out the list and one book", description: "**Done when:** the list and a book's page work on a phone.", priority: 2, labels: [], blocked_by: [], difficulty: "normal", reason: "The first pages of a new site" },
  { id: "add", title: "Add a book by its title", description: "**Done when:** a title finds the book, and saving it puts it on the list.", priority: 2, labels: [], blocked_by: ["layout"], difficulty: "normal", reason: "A form and a search" },
  { id: "share", title: "Share the list with a link", description: "**Done when:** someone with the link reads the list and cannot change it.", priority: 3, labels: [], blocked_by: ["layout"], difficulty: "small", reason: "One read-only page" },
];

const newProject = (text: string): PlanProject => {
  if (!text.includes("clone")) return { start: "new_folder", name: "Reading list", description: "A small site that keeps what we want to read next.", folder: "/home/me/projects/Reading-list" };
  const name = text.includes("missing") ? "missing-books" : "bookshelf";
  return { start: "clone", name, description: "The site we start from.", folder: `/home/me/projects/${name}`, url: `https://github.com/example/${name}.git`, branch: "main", connection: "github" };
};

/** A plan from what the text names: for this project, or with a new one. */
export function demoPlan(text: string): MockReplyPlan {
  if (/project|clone/.test(text)) {
    return {
      text: "This needs a project of its own, so the plan starts with one. Below is the outline: change what you like, and approve it once. The project and the issues are made then, and not before.",
      actions: [{ name: "draft_plan", input: {
        new_project: newProject(text), items: siteItems,
        parent: { title: "A first reading list to use ourselves", description: "**Done when:** we keep our own list there for a week.", priority: 2, labels: [] },
      } }],
    };
  }
  return {
    text: "Here is what we settled as one plan with four steps. Counting comes first, because it tells which failures the retry has to handle. Change the outline as you like; nothing is in Work before you approve it.",
    actions: [{ name: "draft_plan", input: { parent, items } }],
  };
}

/** One item more; the rest stays as the person left it. */
export const demoPlanChange: MockReplyPlan = {
  text: "I added a last step that tells people when an upload is given up. The rest is as you left it.",
  actions: [{ name: "revise_plan", input: { items: [
    { id: "give-up", title: "Say so when an upload is given up", description: "**Done when:** a message names the photo and offers to try again.", priority: 3, labels: [], blocked_by: [], difficulty: "small", reason: "One message" },
  ] } }],
};

/** A draft that read a web page, and an approved plan over issues of the demo. */
export function seedPlanThreads(project: string, issue: (ref: string) => IssueDetail | undefined): AgentThreadView[] {
  const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const thread = (id: string, title: string, minutes: number, asked: string, reply: string, plan: Partial<AgentPlan> & Pick<AgentPlan, "state" | "parent" | "items">, more: Partial<AgentMessage> = {}): AgentThreadView => ({
    id, title, archived: false, research: false, created_at: at(minutes), updated_at: at(minutes), last_activity_at: at(minutes),
    messages: [
      { seq: 1, turn: 1, role: "user", client_id: `demo:${id}`, content: asked, state: "completed", created_at: at(minutes), ...more,
        plans: [{ id: `pln_${id.slice(4)}`, turn: 1, revision: 1, project: { id: project, access: "ok" }, created_at: at(minutes), updated_at: at(minutes), ...plan }] },
      { seq: 2, turn: 1, role: "assistant", content: reply, created_at: at(minutes) },
    ],
  });
  const about = (ref: string, id: string, blocked_by: string[] = []): PlanItem[] => {
    const found = issue(ref);
    return found ? [{ id, title: found.title, description: found.description, priority: found.priority, labels: found.labels, issue_id: found.id, blocked_by, difficulty: "normal", reason: "One clear change with its tests" }] : [];
  };
  const [oauth] = about("ATL-14", "parent");
  return [
    thread("thr_demo_plan", "Uploads on a weak connection", 26, "Read how others handle uploads on a weak connection and turn it into a plan.",
      "Two guides agree on the order: count first, then retry. The outline is below. Nothing of it is in Work before you approve it.",
      { state: "draft", parent, items: structuredClone(items), untrusted: true },
      { research: { queries: ["upload retry weak connection"], pages: [{ url: "https://example.com/guides/resumable-uploads", state: "read" }] } }),
    ...(oauth ? [thread("thr_demo_plan_on", "Sign-in for the release", 95, "Make a plan for what sign-in still needs, and start on it.",
      "The plan is below. I start each issue once what it waits for is done and merged.",
      { state: "created", starts: "on", parent: oauth, items: [...about("ATL-16", "errors"), ...about("ATL-17", "sessions"), ...about("ATL-23", "limit", ["sessions"]), ...about("ATL-26", "licenses")] })] : []),
  ];
}
