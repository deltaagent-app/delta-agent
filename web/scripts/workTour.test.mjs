// The tour of Work after the first setup (npm test): when it opens, where it
// goes and how it ends. The real setup state, wizard and strip with a DOM; only
// the server is faked, at fetch.
import test, { after, before } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://delta.test/work/setup", pretendToBeVisual: true });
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

let server, React, createRoot, load, root, projects, setup, tour;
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
const title = () => window.document.querySelector("#work-tour-title")?.textContent;
const count = () => window.document.querySelector(".demo-bar__count")?.textContent;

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
  assert.deepEqual(keys(() => false, false), ["welcome", "dashboard", "tasks", "review", "handy", "settings", "finish"]);
  assert.ok(!keys(() => true, false).includes("waiting"));
  // Every module has a stop: a new one needs its own.
  const off = new Set();
  keys((module) => off.add(module) && false, false);
  assert.deepEqual([...off].sort(), ["artifacts", "automations", "bake_offs", "connections", "fleet", "git_review", "insights", "issues", "library"]);
  const paths = tour.workTourStops(() => true, false, "tsk_1").filter((stop) => stop.firstTask).map((stop) => stop.path);
  assert.deepEqual(paths, ["/tasks/tsk_1", "/tasks/tsk_1"]);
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
  const total = Number(count().match(/of (\d+)/)[1]);
  const visited = [];
  const next = button("Start the tour");
  next.focus();
  for (let i = 1; i < total; i++) {
    next.click();
    await until(() => count().includes(`${i + 1} of`), `stop ${i + 1}`);
    visited.push(window.location.pathname);
    assert.equal(window.document.activeElement, next, "one button leads on");
    if (i < total - 1) assert.ok(button("End tour"), "every stop can end it");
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
  await until(() => /^Dashboard/.test(title()), "the first page");
  await open([project()], { keep: true, path: "/work" });
  assert.match(title(), /^Dashboard/);
  window.document.querySelector(".demo-bar--tour").dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  await until(() => !title(), "Escape to end it");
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
