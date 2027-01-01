// The task page on a phone, in the real page with a DOM (npm test): a title
// above the conversation and one bar with every control. Only the server is faked.
import test, { after, before } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://delta.test/tasks/t1", pretendToBeVisual: true });
const { window } = dom;
const observer = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
window.ResizeObserver = window.IntersectionObserver = observer;
window.matchMedia = (query) => ({ matches: query === "(max-width: 720px)", media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} });
window.Element.prototype.scrollTo = window.Element.prototype.scrollIntoView = () => {};
// Not in jsdom.
window.HTMLDialogElement.prototype.showModal ??= function () { this.open = true; };
window.HTMLDialogElement.prototype.close ??= function () { this.open = false; };
globalThis.CSS = { escape: (value) => value, supports: () => false };
for (const name of Object.getOwnPropertyNames(window)) {
  if (!(name in globalThis)) Object.defineProperty(globalThis, name, { configurable: true, get: () => window[name] });
}
Object.defineProperty(globalThis, "window", { configurable: true, get: () => window });
for (const name of ["Event", "CustomEvent", "EventTarget"]) globalThis[name] = window[name];

const AT = "2026-03-02T09:00:00Z";
const TASK = {
  id: "t1", title: "Run the suite against a preview build", prompt: "Run it.", repo_path: "/src/shop", agent_kind: "claude",
  status: "waiting", attempt: 1, created_at: AT, updated_at: AT, started_at: AT,
  rubric: ["The suite is green"],
  run: { id: "run1", attempt: 1, started_at: AT },
  background: [{ id: "b1", kind: "shell", command: "npm run preview", description: "Preview server", started_at: AT }],
};

const json = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const stops = [];
let task = TASK;
let server, React, root;

before(async () => {
  globalThis.fetch = async (input, init) => {
    const url = new URL(input, window.location.href);
    if (url.pathname === "/api/tasks/t1/stop" && init?.method === "POST") {
      stops.push(url.pathname);
      task = { ...TASK, status: "stopped", background: [] };
      return json(task);
    }
    if (url.pathname === "/api/tasks/t1") return json(task);
    if (url.pathname === "/api/tasks/t1/messages") return json({ messages: [] });
    return json({ error: { code: "not_found", message: "not here" } }, 404);
  };
  server = await createServer({
    root: fileURLToPath(new URL("..", import.meta.url)),
    // Test files run at the same time: a shared cache folder makes them collide.
    cacheDir: "node_modules/.vite-test/taskPhone",
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    optimizeDeps: { noDiscovery: true, include: [] },
    appType: "custom",
    logLevel: "error",
  });
  React = await import("react");
  const { createRoot } = await import("react-dom/client");
  const load = (path) => server.ssrLoadModule(path);
  await load("/src/i18n/index.tsx");
  const { RouterProvider } = await load("/src/lib/router.tsx");
  const { ProjectProvider } = await load("/src/lib/project.tsx");
  const { SetupProvider } = await load("/src/lib/setup.ts");
  const { TaskDetail } = await load("/src/pages/TaskDetail.tsx");
  const { PhoneShellContext } = await load("/src/components/Rail.tsx");
  const h = React.createElement;
  const shell = {
    pathname: "/tasks/t1", dashboard: null, triage: 0, waitingOnMe: 0, streamStatus: "open", isMock: false, filesOpen: false,
    onToggleFiles() {}, onShowHelp() {}, onOpenSearch() {}, onNewTask() {},
  };
  root = createRoot(window.document.body.appendChild(window.document.createElement("div")));
  root.render(h(RouterProvider, null, h(ProjectProvider, null, h(SetupProvider, null,
    h(PhoneShellContext.Provider, { value: shell }, h(TaskDetail, { id: "t1", pollMs: 60_000 }))))));
});

after(async () => {
  root?.unmount();
  await server?.close();
  window.close();
});

const until = async (check, what) => {
  for (let i = 0; i < 500; i++) {
    const found = check();
    if (found) return found;
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
  assert.fail(`never saw ${what}:\n${window.document.body.textContent}`);
};
const $ = (selector) => window.document.querySelector(selector);
const all = (selector) => [...window.document.querySelectorAll(selector)];
const row = (name) => all('[role="menuitem"], [role="menu"] button, .astryx-bottom-sheet button').find((item) => item.textContent.startsWith(name));

test("every control is in the one bar, and Terminal and Stop only in its menu", async () => {
  await until(() => $(".task-tabbar"), "the bar");
  assert.equal($(".task-action-bar"), null, "no bar above the conversation");
  assert.equal($(".task-bar"), null, "no tab strip above the conversation");
  assert.equal($("h1").textContent, TASK.title);
  assert.deepEqual(all('.task-tabbar [role="tab"]').map((tab) => tab.id), ["tab-conversation", "tab-changes", "tab-details"]);
  const bar = $(".task-tabbar .tabbar__list").textContent;
  assert.doesNotMatch(bar, /Terminal|Stop/);

  $(".task-tabbar__more").click();
  await until(() => row("Terminal"), "Terminal in the menu");
  assert.ok(row("Stop"), "Stop in the menu");
  assert.ok(row("Go to"), "the app's pages in the menu");
  $(".task-tabbar__more").click();
});

test("background jobs are a lamp in the bar, and a tap says what they are", async () => {
  assert.equal($(".background-jobs"), null, "no panel above the reply box");
  assert.doesNotMatch(window.document.body.textContent, /npm run preview/);
  const jobs = $(".task-tabbar__jobs").closest("button");
  assert.match(jobs.textContent, /1.*Jobs/);
  jobs.click();
  await until(() => window.document.body.textContent.includes("npm run preview"), "the job's command");
});

test("the title opens to its whole length, and Details has the definition of done", async () => {
  const title = $("h1 button");
  assert.equal(title.getAttribute("aria-expanded"), "false");
  title.click();
  await until(() => $("h1 button").getAttribute("aria-expanded") === "true", "the whole title");
  assert.doesNotMatch(window.document.body.textContent, /The suite is green/);
  $("#tab-details").click();
  await until(() => $("#panel-details")?.textContent.includes("The suite is green"), "the definition of done");
});

test("Stop in the menu stops the task, and the jobs leave the bar", async () => {
  $(".task-tabbar__more").click();
  (await until(() => row("Stop"), "Stop")).click();
  await until(() => stops.length === 1, "the stop");
  await until(() => !$(".task-tabbar__jobs"), "a bar without jobs");
  assert.doesNotMatch(window.document.body.textContent, /npm run preview/, "its dialog closes too");
});
