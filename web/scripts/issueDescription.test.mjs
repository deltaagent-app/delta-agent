import test, { after, before } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

// Renders the component the issue page uses, through the app's own Vite
// config, and looks at the markup the browser would get.
let server;
let IssueDescription;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("..", import.meta.url)),
    // Test files run at the same time: a shared cache folder makes them collide.
    cacheDir: "node_modules/.vite-test/issueDescription",
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    optimizeDeps: { noDiscovery: true, include: [] },
    appType: "custom",
    logLevel: "error",
  });
  ({ IssueDescription } = await server.ssrLoadModule("/src/components/IssueDescription.tsx"));
});

after(() => server?.close());

const render = (source, description) => renderToStaticMarkup(createElement(IssueDescription, { source, description }));

const ADDRESS = "https://evil.test/p.png?d=secret";
const FORMS = {
  inline: `Look ![chart](${ADDRESS})`,
  reference: `![chart][r]\n\n[r]: ${ADDRESS}`,
  linked: `[![chart](${ADDRESS})](https://a.test/)`,
  "in a table": `| a |\n| --- |\n| ![chart](${ADDRESS}) |`,
  html: `<img src="${ADDRESS}">\n\ntext <img src="${ADDRESS}">`,
};

test("a brief filed from an Agent thread never loads an image", () => {
  for (const [name, brief] of Object.entries(FORMS)) {
    const html = render("agent_thread", brief);
    assert.doesNotMatch(html, /<(img|image|picture|source|video)\b|url\(|srcset|rel="preload"/i, name);
  }
  assert.match(render("agent_thread", FORMS.inline), /<a [^>]*href="https:\/\/evil\.test\/p\.png\?d=secret"[^>]*>[^<]*evil\.test/);
});

test("a diagram in a filed brief that could load an image waits for a click", () => {
  const brief = "```mermaid\nflowchart TD\n A@{ img: \"" + ADDRESS + "\" }\n```";
  assert.match(render("agent_thread", brief), /Not drawn yet/);
  assert.doesNotMatch(render("agent_thread", "```mermaid\nflowchart TD\n A --> B\n```"), /Not drawn yet/);
  assert.doesNotMatch(render("human", brief), /Not drawn yet/);
});

test("other issues still show their images", () => {
  for (const source of ["human", "agent", "trigger", "tracker"]) {
    assert.match(render(source, FORMS.inline), /<img /, source);
  }
});
