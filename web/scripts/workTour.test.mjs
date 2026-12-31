// The tour of Work after the first setup (npm test): when it opens, where it
// goes, what it lights and how it ends. The real setup state, wizard and overlay
// with a DOM; only the server is faked, at fetch.
import test, { after, before } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://delta.test/work/setup", pretendToBeVisual: true });
const { window } = dom;
const observer = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
window.ResizeObserver = window.IntersectionObserver = observer;
// A fine pointer: the desktop, where focus moves to the message box.
window.matchMedia = (query) => ({ matches: query === "(pointer: fine)", media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} });
// jsdom has no modal dialogs.
window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
window.HTMLDialogElement.prototype.close = function () { this.open = false; };
window.Element.prototype.scrollTo = window.Element.prototype.scrollIntoView = () => {};
for (const name of Object.getOwnPropertyNames(window)) {
  if (!(name in globalThis)) Object.defineProperty(globalThis, name, { configurable: true, get: () => window[name] });
}
Object.defineProperty(globalThis, "window", { configurable: true, get: () => window });
for (const name of ["Event", "CustomEvent", "EventTarget"]) globalThis[name] = window[name];

let server, React, createRoot, load, root, projects, setup, tour, spotlight;
const json = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const project = (extra = {}) => ({ id: "p1", name: "Shop", path: "/shop", archived: false, ...extra });

before(async () => {
  globalThis.fetch = async (input) => {
    const { pathname } = new URL(input, window.location.href);
    if (pathname === "/api/projects") return json({ projects });
    return json({ error: { code: "not_found", message: "not here" } }, 404);
  };
  server = await createServer({
    root: fileURLToPath(new URL("..", import.meta.url)),
    // Test files run at the same time: a shared cache folder makes them collide.
    cacheDir: "node_modules/.vite-test/workTour",
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    optimizeDeps: { noDiscovery: true, include: [] },
    appType: "custom",
    logLevel: "error",
  });
  React = await import("react");
  ({ createRoot } = await import("react-dom/client"));
  load = {};
  for (const file of ["i18n/index.tsx", "lib/router.tsx", "lib/project.tsx", "lib/setup.ts", "components/SetupWizard.tsx", "components/WorkTour.tsx"]) {
    Object.assign(load, await server.ssrLoadModule(`/src/${file}`));
  }
  tour = await server.ssrLoadModule("/src/lib/workTour.ts");
  spotlight = await server.ssrLoadModule("/src/lib/spotlight.ts");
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
const title = () => window.document.querySelector(".tour__title")?.textContent;
const count = () => window.document.querySelector(".tour__count")?.textContent;

// The wizard on /work/setup and the tour elsewhere, as the shell has them.
async function open(list, { keep = false, path = "/work/setup" } = {}) {
  root?.unmount();
  window.document.body.innerHTML = "";
  if (!keep) window.localStorage.clear();
  projects = list;
  window.history.replaceState(null, "", path);
  const Page = () => {
    setup = load.useSetup();
    const { pathname } = load.useLocation();
    const { ready } = load.useProject();
    if (!ready) return null;
    return React.createElement("main", { id: "main", tabIndex: -1 },
      React.createElement(pathname === "/work/setup" ? load.SetupWizard : load.WorkTour));
  };
  root = createRoot(window.document.body.appendChild(window.document.createElement("div")));
  const wrap = [load.RouterProvider, load.ProjectProvider, load.SetupProvider];
  root.render(wrap.reduceRight((child, provider) => React.createElement(provider, null, child), React.createElement(Page)));
  await until(() => window.document.getElementById("main"), "the page");
  await settle();
}
const finish = async (path = "/work") => {
  setup.closeSetup();
  window.history.pushState(null, "", path);
  window.dispatchEvent(new window.PopStateEvent("popstate"));
  await settle();
};

test("the stops follow the modules, accounts and the first task", () => {
  const keys = (...args) => tour.workTourStops(...args).map((stop) => stop.key);
  const all = keys(() => true, true);
  assert.equal(new Set(all).size, all.length);
  assert.deepEqual(keys(() => false, false), ["welcome", "line", "needsYou", "brief", "tasks", "newTask", "settings", "project", "search", "pause", "finish"]);
  assert.ok(!keys(() => true, false).includes("waiting"));
  // Every module has a stop: a new one needs its own.
  const off = new Set();
  keys((module) => off.add(module) && false, false);
  assert.deepEqual([...off].sort(), ["artifacts", "automations", "bake_offs", "connections", "fleet", "git_review", "insights", "issues", "library"]);
  const paths = tour.workTourStops(() => true, false, "tsk_1").filter((stop) => stop.path === "/tasks/tsk_1").map((stop) => stop.key);
  assert.deepEqual(paths, ["reply", "review"]);
});

test("every stop lights an area that exists", () => {
  const src = fileURLToPath(new URL("../src", import.meta.url));
  const marked = new Set(readdirSync(src, { recursive: true })
    .filter((file) => file.endsWith(".tsx"))
    .flatMap((file) => [...readFileSync(`${src}/${file}`, "utf8").matchAll(/data-tour="([\w-]+)"/g)].map((match) => match[1])));
  for (const stop of tour.workTourStops(() => true, true, "tsk_1")) {
    assert.equal(stop.areas.length > 0, stop.key !== "welcome", stop.key);
    for (const area of stop.areas) assert.ok(marked.has(area), `${stop.key}: ${area}`);
  }
});

test("the card stays on screen and off the light", () => {
  const card = { width: 400, height: 200 };
  const clear = (a, b) => a.x + a.width <= b.x || b.x + b.width <= a.x || a.y + a.height <= b.y || b.y + b.height <= a.y;
  for (const [view, size, left] of [[{ width: 1440, height: 900 }, card, 240], [{ width: 390, height: 844 }, { width: 362, height: 230 }, 0]]) {
    for (const area of [
      { x: left + 20, y: 90, width: view.width - left - 40, height: 120 },
      { x: left + 20, y: view.height - 160, width: view.width - left - 40, height: 150 },
      { x: view.width - 60, y: 8, width: 44, height: 44 },
      { x: left + 20, y: 90, width: view.width - left - 40, height: 3000 },
      { x: 8, y: 60, width: 200, height: 780 },
    ]) {
      const { light, x, y } = spotlight.placeCard(spotlight.litBox(area, view), size, view, left);
      const at = { x, y, ...size };
      assert.ok(x >= 0 && y >= 0 && x + size.width <= view.width && y + size.height <= view.height, JSON.stringify([area, at]));
      assert.ok(clear(light, at), JSON.stringify([area, light, at]));
      assert.ok(light.width > 0 && light.height > 0, JSON.stringify([area, light]));
    }
  }
  const middle = spotlight.placeCard(null, card, { width: 1440, height: 900 });
  assert.deepEqual([middle.x, middle.y], [520, 350]);
});

test("a stop whose module goes off gives way to the one before it", () => {
  const stops = tour.workTourStops((module) => module !== "issues", false);
  assert.equal(stops[tour.workTourIndex(stops, "issues")].key, "bakeOffs");
  assert.equal(tour.workTourIndex(stops, "unknown"), 0);
});

test("the first setup ends in the tour, which visits each page and stops for good", async () => {
  await open([]);
  assert.equal(title(), undefined);
  await finish();
  assert.equal(title(), "Your setup is done");
  assert.equal(window.location.pathname, "/work", "it asks before it goes anywhere");
  const visited = [];
  const next = button("Start the tour");
  assert.equal(window.document.activeElement, next);
  next.click();
  await until(count, "the first stop");
  const total = Number(count().match(/of (\d+)/)[1]);
  for (let i = 1; i <= total; i++) {
    if (i > 1) next.click();
    await until(() => count() === `${i} of ${total}`, `stop ${i}`);
    await settle();
    visited.push(window.location.pathname);
    assert.equal(window.document.activeElement, next, "one button leads on");
    if (i < total) assert.ok(button("End tour"), "every stop can end it");
  }
  for (const page of ["/tasks", "/bake-offs", "/issues", "/automations", "/insights", "/library", "/artifacts", "/connections", "/branches", "/pull-requests", "/settings"]) {
    assert.ok(visited.includes(page), page);
  }
  button("Start working").click();
  await until(() => !title(), "the end");
  assert.equal(window.document.activeElement.id, "main");
  await open([project()], { keep: true, path: "/work" });
  assert.equal(title(), undefined, "a reload does not bring it back");
});

test("it can be declined, ended midway and kept across a reload", async () => {
  await open([]);
  await finish();
  button("Skip, start working").click();
  await until(() => !title(), "the skip");

  await open([]);
  await finish();
  button("Start the tour").click();
  await until(() => /one line/.test(title()), "the first page");
  const press = (key) => window.document.activeElement.dispatchEvent(new window.KeyboardEvent("keydown", { key, bubbles: true }));
  press("ArrowRight");
  await until(() => count().startsWith("2 "), "the arrow key to lead on");
  press("ArrowLeft");
  await until(() => count().startsWith("1 "), "the arrow key to lead back");
  await open([project()], { keep: true, path: "/work" });
  assert.match(title(), /one line/);
  // The browser turns Escape into a cancel of the dialog.
  window.document.querySelector(".tour").dispatchEvent(new window.Event("cancel", { cancelable: true }));
  await until(() => !title(), "Escape to end it");
});

test("the last stop leads to the task setup started", async () => {
  await open([]);
  await finish();
  setup.updateSetup({ guideTaskId: "tsk_1", tour: "finish" });
  await until(() => button("Start working"), "the last stop");
  await settle();
  button("Start working").click();
  await until(() => !title(), "the end");
  await settle();
  assert.equal(window.location.pathname, "/tasks/tsk_1");
});

test("leaving the page it is on ends it", async () => {
  await open([]);
  await finish();
  button("Start the tour").click();
  await until(() => count()?.startsWith("1 "), "the first stop");
  window.history.pushState(null, "", "/issues");
  window.dispatchEvent(new window.PopStateEvent("popstate"));
  await until(() => !title(), "the end");
  assert.equal(window.location.pathname, "/issues");
});

test("a setup run again never opens it", async () => {
  await open([project()]);
  await finish();
  assert.equal(title(), undefined);
  // An archived project is still from an earlier setup.
  await open([project({ archived: true })]);
  await finish();
  assert.equal(title(), undefined);
  // A first setup left halfway does not make a later one the first.
  await open([]);
  setup.openSetup("agents");
  projects = [project()];
  await open(projects, { keep: true });
  setup.openSetup("agents");
  await finish();
  assert.equal(title(), undefined);
});

test("setup left open in a second tab does not take the tour away", async () => {
  await open([]);
  const key = Object.keys(window.localStorage).find((name) => name.startsWith("platform.setup"));
  // The other tab made the project and finished; this one still lists none.
  const finished = JSON.stringify({ step: "agents", initial: false, tour: "welcome" });
  window.localStorage.setItem(key, finished);
  window.dispatchEvent(new window.StorageEvent("storage", { key, newValue: finished }));
  await settle();
  assert.equal(JSON.parse(window.localStorage.getItem(key)).tour, "welcome");
  assert.equal(setup.tour, "welcome");
});
