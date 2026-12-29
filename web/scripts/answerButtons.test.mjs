// The answer buttons under an Agent reply, in the real chat pane with a DOM
// (npm test). Only the server is faked, at fetch.
import test, { after, before } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://delta.test/agent/t1", pretendToBeVisual: true });
const { window } = dom;
const observer = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
window.ResizeObserver = window.IntersectionObserver = observer;
// A fine pointer: the desktop, where focus moves to the message box.
window.matchMedia = (query) => ({ matches: query === "(pointer: fine)", media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} });
window.Element.prototype.scrollTo = window.Element.prototype.scrollIntoView = () => {};
for (const name of Object.getOwnPropertyNames(window)) {
  if (!(name in globalThis)) Object.defineProperty(globalThis, name, { configurable: true, get: () => window[name] });
}
Object.defineProperty(globalThis, "window", { configurable: true, get: () => window });
for (const name of ["Event", "CustomEvent", "EventTarget"]) globalThis[name] = window[name];

const QUESTION = "Which one do you want?\n\n- The red one\n- The blue one";
let server, React, createRoot, ChatPane, RouterProvider, ProjectProvider, i18n;
// Each test has its own thread: the page remembers a thread's landed sends.
let posts, answer, root, session, thread, threads = 0;
let messages, patch;

const json = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const turn = (seq, content, state) => ({ id: `m${seq}`, seq, turn: seq, role: "user", content, state, client_id: `c${seq}`, created_at: "2026-03-02T09:00:00Z" });
const reply = { id: "m2", seq: 2, turn: 1, role: "assistant", content: QUESTION, created_at: "2026-03-02T09:00:01Z" };

before(async () => {
  globalThis.fetch = async (input, init = {}) => {
    const { pathname } = new URL(input, window.location.href);
    if (pathname === `/api/threads/${thread}/messages`) {
      posts.push(JSON.parse(init.body));
      return answer(posts.at(-1));
    }
    if (pathname === `/api/threads/${thread}` && init.method === "PATCH") return patch();
    if (pathname === `/api/threads/${thread}`) {
      return json({ id: thread, title: "Colours", messages, created_at: "", updated_at: "" });
    }
    return json({ error: { code: "not_found", message: "not here" } }, 404);
  };
  server = await createServer({
    root: fileURLToPath(new URL("..", import.meta.url)),
    // Test files run at the same time: a shared cache folder makes them collide.
    cacheDir: "node_modules/.vite-test/answerButtons",
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    optimizeDeps: { noDiscovery: true, include: [] },
    appType: "custom",
    logLevel: "error",
  });
  React = await import("react");
  ({ createRoot } = await import("react-dom/client"));
  i18n = await server.ssrLoadModule("/src/i18n/index.tsx");
  ({ RouterProvider } = await server.ssrLoadModule("/src/lib/router.tsx"));
  ({ ProjectProvider } = await server.ssrLoadModule("/src/lib/project.tsx"));
  ({ ChatPane } = await server.ssrLoadModule("/src/pages/agent/ChatPane.tsx"));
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
const settle = () => new Promise((resolve) => setTimeout(resolve, 60));
const button = (name) => [...window.document.querySelectorAll("button")].find((b) => b.textContent.trim() === name);
const composer = () => window.document.querySelector('[contenteditable="true"]');
const pending = () => new Promise(() => {});
const accepted = ({ client_id, content }) => json({ ...turn(3, content, "pending"), client_id });

const answered = [turn(1, "Pick a colour", "completed"), reply];

async function open(t, { draft = "", respond = accepted, history = answered, ready = "The red one" } = {}) {
  root?.unmount();
  window.document.body.innerHTML = "";
  thread = `t${++threads}`;
  posts = [];
  answer = respond;
  messages = history;
  session = { agent: `/agent/${thread}`, agentId: "", work: "/work", title: "", drafts: draft ? { [thread]: draft } : {}, outbox: {} };
  const host = window.document.body.appendChild(window.document.createElement("div"));
  root = createRoot(host);
  root.render(React.createElement(RouterProvider, null, React.createElement(ProjectProvider, null, React.createElement(ChatPane, {
    id: thread, session, save() {}, pollMs: 60_000, streamStatus: "open", writable: true, admin: false, canResume: false,
    onOpenThreads() {}, focusSignal: 0, agents: [], agentId: "", builtin: { paused: false }, onAgent() {},
    onSetUpProject() {}, onViewAgent() {}, onDeleted() {},
  }))));
  return ready ? until(() => button(ready), ready) : null;
}

test("one click sends the answer as the next message", async (t) => {
  (await open(t)).click();
  await until(() => posts.length, "the send");
  await settle();
  assert.equal(posts.length, 1);
  assert.equal(posts[0].content, "The red one");
  assert.ok(posts[0].client_id);
  assert.equal(button("The red one"), undefined, "the buttons go once the turn started");
  assert.equal(composer().textContent, "");
});

test("an answer is a native button, so Enter and Space press it", async (t) => {
  const red = await open(t);
  assert.equal(red.tagName, "BUTTON");
  assert.equal(red.type, "button");
  assert.equal(red.disabled, false);
  red.focus();
  assert.equal(window.document.activeElement, red);
});

test("a double click sends the answer once", async (t) => {
  const red = await open(t, { respond: pending });
  red.click();
  red.click();
  button("The blue one")?.click();
  await settle();
  assert.deepEqual(posts.map((post) => post.content), ["The red one"]);
});

test("a draft in the message box is neither sent nor lost", async (t) => {
  const red = await open(t, { draft: "half a thought" });
  await until(() => composer().textContent === "half a thought", "the draft");
  red.click();
  await until(() => posts.length, "the send");
  await settle();
  assert.equal(posts[0].content, "The red one");
  assert.equal(composer().textContent, "half a thought");
  assert.equal(session.drafts[thread], "half a thought");
});

test("while a send is on its way no other answer can be sent", async (t) => {
  (await open(t, { respond: pending })).click();
  await settle();
  const blue = button("The blue one");
  assert.ok(!blue || blue.disabled);
  blue?.click();
  await settle();
  assert.equal(posts.length, 1);
});

test("an answer waits for a setting that is being saved, and goes once", async (t) => {
  let save;
  patch = () => new Promise((resolve) => { save = () => resolve(json({ id: thread, research: true })); });
  const red = await open(t);
  button(i18n.t("webResearch.label")).click();
  red.click();
  red.click();
  await until(() => button("The blue one").disabled, "the buttons held");
  button("The blue one").click();
  await settle();
  assert.equal(posts.length, 0);
  save();
  await until(() => posts.length, "the send");
  await settle();
  assert.deepEqual(posts.map((post) => post.content), ["The red one"]);
});

test("a reply that is still being written offers no answer to send", async (t) => {
  // The message of the turn under way has its own Edit button.
  await open(t, { history: [...answered, turn(3, "Another one", "pending")], ready: "" });
  await until(() => window.document.body.textContent.includes("Another one"), "the pending turn");
  assert.equal(button("The red one"), undefined);
});

test("a failed send shows why and can be sent again", async (t) => {
  let fail = true;
  const red = await open(t, {
    respond: (post) => (fail ? json({ error: { code: "unavailable", message: "no" } }, 503) : accepted(post)),
  });
  red.click();
  const again = await until(() => button(i18n.t("agentChat.sendAgain")), "Send again");
  assert.match(window.document.body.textContent, /The red one/);
  assert.ok(window.document.querySelector('[role="alert"]'));
  fail = false;
  again.click();
  await until(() => posts.length === 2, "the second send");
  assert.deepEqual([posts[1].content, posts[1].client_id], ["The red one", posts[0].client_id]);
});

test("discarding a failed answer brings the buttons back", async (t) => {
  (await open(t, { respond: () => json({ error: { code: "paused", message: "paused" } }, 409) })).click();
  const discard = await until(() => button(i18n.t("agentChat.discard")), "Discard");
  discard.click();
  await until(() => button("The red one"), "the answer buttons again");
});
