// Agent mode on a phone, in the real page with a DOM (npm test): the inbox with
// its agent filter, a thread over it and the way back. Only the server is faked.
import test, { after, before } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://delta.test/agent", pretendToBeVisual: true });
const { window } = dom;
const observer = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
window.ResizeObserver = window.IntersectionObserver = observer;
// A narrow screen with a coarse pointer.
window.matchMedia = (query) => ({ matches: query === "(max-width: 860px)", media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} });
window.Element.prototype.scrollTo = window.Element.prototype.scrollIntoView = () => {};
// Not in jsdom; the ids here need no escaping.
globalThis.CSS = { escape: (value) => value };
for (const name of Object.getOwnPropertyNames(window)) {
  if (!(name in globalThis)) Object.defineProperty(globalThis, name, { configurable: true, get: () => window[name] });
}
Object.defineProperty(globalThis, "window", { configurable: true, get: () => window });
for (const name of ["Event", "CustomEvent", "EventTarget"]) globalThis[name] = window[name];

const AGENT = { id: "tag_docs", name: "Docs", instructions: "", projects: [], autonomy: "ask_first", limits: {}, choice: {}, created_at: "", updated_at: "" };
const thread = (id, agent, waits) => ({
  id, title: `Thread ${id}`, agent_id: agent, created_at: "2026-03-02T09:00:00Z", updated_at: "2026-03-02T09:00:00Z", last_activity_at: "2026-03-02T09:00:00Z",
  state: waits ? "needs_you" : "recent", needs_you: waits ? { reason: "reply", since: "2026-03-02T09:00:00Z", count: 1 } : undefined,
});
// Two wait with the built-in agent and one with Docs.
const THREADS = [thread("t1", undefined, true), thread("t2", undefined, true), thread("t3", AGENT.id, true), thread("t4", AGENT.id, false)];

const json = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
/** As the server does it: the counts are about every thread, whatever the filter. */
function list(url) {
  const agent = url.searchParams.get("agent");
  const waits = THREADS.filter((one) => one.state === "needs_you");
  const agents = {};
  for (const one of waits) agents[one.agent_id ?? "builtin"] = (agents[one.agent_id ?? "builtin"] ?? 0) + 1;
  const shown = THREADS.filter((one) => agent === null || (one.agent_id ?? "builtin") === agent);
  return {
    threads: shown,
    needs_you: { total: waits.length, other_agents: agent === null ? 0 : waits.filter((one) => (one.agent_id ?? "builtin") !== agent).length, agents },
  };
}

let server, React, root;

before(async () => {
  globalThis.fetch = async (input) => {
    const url = new URL(input, window.location.href);
    if (url.pathname === "/api/threads") return json(list(url));
    if (url.pathname === "/api/thread-agents") return json({ agents: [AGENT], builtin: { autonomy: "ask_first", limits: {} }, limit_defaults: {} });
    if (url.pathname === "/api/thread-agent-groups") return json({ groups: [] });
    const one = THREADS.find((entry) => url.pathname === `/api/threads/${entry.id}`);
    if (one) return json({ ...one, messages: [] });
    return json({ error: { code: "not_found", message: "not here" } }, 404);
  };
  server = await createServer({
    root: fileURLToPath(new URL("..", import.meta.url)),
    // Test files run at the same time: a shared cache folder makes them collide.
    cacheDir: "node_modules/.vite-test/agentPhone",
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    optimizeDeps: { noDiscovery: true, include: [] },
    appType: "custom",
    logLevel: "error",
  });
  React = await import("react");
  const { createRoot } = await import("react-dom/client");
  const load = (path) => server.ssrLoadModule(path);
  await load("/src/i18n/index.tsx");
  const { RouterProvider, useLocation } = await load("/src/lib/router.tsx");
  const { ProjectProvider } = await load("/src/lib/project.tsx");
  const { AgentHome } = await load("/src/pages/AgentHome.tsx");
  const { ModeContext, ModeSwitch } = await load("/src/components/ModeSwitch.tsx");
  const { useWaitingThreads } = await load("/src/hooks/useWaitingThreads.ts");
  const session = { agent: "/agent", agentId: "", work: "/work", title: "", drafts: {}, outbox: {} };
  const h = React.createElement;
  function Page() {
    const { pathname } = useLocation();
    const waiting = useWaitingThreads(undefined, "open");
    // The switch as it reads in Work mode, beside the page.
    return h(ModeContext.Provider, { value: { scope: "work", agent: "/agent", work: "/work", waiting } },
      h(ModeSwitch),
      h(AgentHome, { id: pathname.split("/")[2], session, save() {}, pollMs: 60_000, streamStatus: "open" }));
  }
  root = createRoot(window.document.body.appendChild(window.document.createElement("div")));
  root.render(h(RouterProvider, null, h(ProjectProvider, null, h(Page))));
});

after(async () => {
  root?.unmount();
  await server?.close();
  window.close();
});

const until = async (check, what) => {
  for (let i = 0; i < 300; i++) {
    const found = check();
    if (found) return found;
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
  assert.fail(`never saw ${what}:\n${window.document.body.textContent}`);
};
const $ = (selector) => window.document.querySelector(selector);
const rows = () => [...window.document.querySelectorAll(".agent-chat__side [data-thread]")].map((row) => row.dataset.thread);
const inSwitch = () => $(".mode-switch .waiting-count [aria-hidden]")?.textContent;
const onBack = () => $(".agent-pane__threads .waiting-count [aria-hidden]")?.textContent;

test("the filter and the place in the list outlast a thread, and the counts are of all agents", async () => {
  await until(() => rows().length === 4, "the inbox");
  assert.equal($(".agent-pane__threads"), null, "the inbox is the page: no thread beside it");
  const pick = await until(() => [...window.document.querySelectorAll(".agent-agents__pick")].find((b) => b.textContent.includes("Docs")), "the agent");
  pick.click();
  await until(() => rows().join() === "t3,t4", "the filtered list");
  assert.equal(window.location.pathname, "/agent", "filtering stays in the inbox");
  assert.equal(inSwitch(), "3", "every agent's, not the filtered one's");

  const nav = $(".agent-inbox");
  $('[data-thread="t3"] a').click();
  await until(() => window.location.pathname === "/agent/t3" && $(".agent-pane__threads"), "the thread");
  assert.equal(onBack(), "2", "the other agents' threads count, the open one does not");
  assert.equal(inSwitch(), "3", "each thread once");

  $(".agent-pane__threads button").click();
  await until(() => window.location.pathname === "/agent" && !$(".agent-pane__threads"), "the inbox again");
  assert.equal($(".agent-inbox"), nav, "the same list, not one built again, so it keeps its scroll");
  assert.equal(rows().join(), "t3,t4");
  assert.ok($(".agent-inbox__filter"), "still filtered");
  await until(() => window.document.activeElement === $('[data-thread="t3"] a'), "focus on the row left");
});
