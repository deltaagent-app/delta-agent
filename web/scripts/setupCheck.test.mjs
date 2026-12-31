// Check again in the setup wizard: beside each install and sign-in command, and
// by itself on coming back from the terminal (npm test). The real wizard with a
// DOM; only the server is faked, at fetch.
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

let server, React, createRoot, SetupWizard, RouterProvider, ProjectProvider, SetupProvider, root;
// What the CLIs answer now, and how often the server was asked to check.
let codex, checks, fail, hold;

const json = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const agent = (kind, label, state) => ({
  kind, label, binary: kind, configured: false, installed: state !== "missing",
  ...(state === "missing" ? { install: { command: `install ${kind}`, docs: "https://example.com" } } : { path: `/bin/${kind}`, version: "1.0.0" }),
  compat: "ok", range: { min: "1.0.0", verified: "1.0" },
  sign_in: { state: state === "missing" ? "unknown" : state }, login_command: `${kind} login`,
});
const status = () => ({
  agents: [agent("claude", "Claude Code", "missing"), agent("codex", "Codex", codex)],
  isolation: "host", checked_at: new Date(Date.UTC(2026, 2, 2, 9, 0, checks)).toISOString(),
  runtime: { backend: "direct", health: { ok: true }, host_supported: true, herdr: { binary: "herdr" } }, access: {},
});

before(async () => {
  globalThis.fetch = async (input) => {
    const url = new URL(input, window.location.href);
    if (url.pathname === "/api/setup") {
      if (url.searchParams.get("refresh")) {
        checks++;
        await hold;
        if (fail) return json({ error: { code: "internal", message: "broken" } }, 500);
      }
      return json(status());
    }
    if (url.pathname === "/api/settings") return json({ allowed_agents: [], editable: { "agents.allowed": { value: [] } } });
    return json({ error: { code: "not_found", message: "not here" } }, 404);
  };
  server = await createServer({
    root: fileURLToPath(new URL("..", import.meta.url)),
    // Test files run at the same time: a shared cache folder makes them collide.
    cacheDir: "node_modules/.vite-test/setupCheck",
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    optimizeDeps: { noDiscovery: true, include: [] },
    appType: "custom",
    logLevel: "error",
  });
  React = await import("react");
  ({ createRoot } = await import("react-dom/client"));
  await server.ssrLoadModule("/src/i18n/index.tsx");
  ({ RouterProvider } = await server.ssrLoadModule("/src/lib/router.tsx"));
  ({ ProjectProvider } = await server.ssrLoadModule("/src/lib/project.tsx"));
  ({ SetupProvider } = await server.ssrLoadModule("/src/lib/setup.ts"));
  ({ SetupWizard } = await server.ssrLoadModule("/src/components/SetupWizard.tsx"));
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
const button = (label) => window.document.querySelector(`button[aria-label="Check again: ${label}"]`);
const row = (label) => [...window.document.querySelectorAll(".wizard-agent")].find((li) => li.textContent.includes(label));

async function open(state) {
  root?.unmount();
  window.document.body.innerHTML = "";
  window.localStorage.clear();
  codex = state;
  checks = 0;
  fail = false;
  hold = undefined;
  root = createRoot(window.document.body.appendChild(window.document.createElement("div")));
  const wrap = [RouterProvider, ProjectProvider, SetupProvider];
  root.render(wrap.reduceRight((child, provider) => React.createElement(provider, null, child), React.createElement(SetupWizard)));
  await until(() => row("Codex"), "the agents");
}

test("installing, then signing in, each show after Check again beside the command", async () => {
  await open("missing");
  button("Codex").click();
  await until(() => /Checked at .*: still not found\./.test(row("Codex").textContent), "that nothing changed");
  assert.doesNotMatch(row("Claude Code").textContent, /Checked at/, "only the row that asked answers");

  codex = "signed_out";
  button("Codex").click();
  await until(() => row("Codex").textContent.includes("codex login"), "the sign-in command");
  assert.doesNotMatch(row("Codex").textContent, /Checked at/);
  button("Codex").click();
  await until(() => /still not signed in/.test(row("Codex").textContent), "that the sign-in is still missing");

  codex = "signed_in";
  button("Codex").focus();
  button("Codex").click();
  await until(() => !button("Codex"), "the button to go");
  await settle();
  const use = row("Codex").querySelector("input");
  assert.equal(use.checked, true, "a CLI that is ready is offered");
  assert.equal(window.document.activeElement, use, "keyboard focus stays in the row");
  assert.ok(button("Claude Code"), "the others keep theirs");
});

test("coming back to the page checks by itself", async () => {
  await open("missing");
  codex = "signed_in";
  window.dispatchEvent(new window.Event("focus"));
  await until(() => !button("Codex"), "the installed CLI");
});

test("a click that also brings the page to the front asks once", async () => {
  await open("missing");
  let release;
  hold = new Promise((resolve) => { release = resolve; });
  window.dispatchEvent(new window.Event("focus"));
  button("Codex").click();
  await until(() => button("Codex").textContent.includes("Checking"), "that it is checking");
  release();
  await until(() => /still not found/.test(row("Codex").textContent), "the answer");
  assert.equal(checks, 1);
});

test("a failed check claims nothing", async () => {
  await open("missing");
  fail = true;
  button("Codex").click();
  await until(() => checks === 1, "the check");
  await settle();
  assert.doesNotMatch(row("Codex").textContent, /Checked at|Checking/);
});
