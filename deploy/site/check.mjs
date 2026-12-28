// Checks the website the way a visitor and the go command reach it: every
// internal link and fragment, the redirects, the demo's fallback, the module
// path, and that no page loads anything from another host.
//
//   node check.mjs              the build in out/, served by preview.mjs
//   node check.mjs --live       deltaagent.app itself, after a deploy
//   node check.mjs --external   also list the links that leave the site
import { startPreview } from "./preview.mjs";

const SITE = "https://deltaagent.app";
const DEMO = "https://demo.deltaagent.app";
const MODULE_TAG =
  '<meta name="go-import" content="deltaagent.app/delta-agent git https://github.com/deltaagent-app/delta-agent.git">';

const live = process.argv.includes("--live");
const problems = [];
const external = new Set();
const pages = new Map();
const ok = (condition, message) => condition || problems.push(message);

const preview = live ? null : await startPreview();
const get = (url) => {
  const options = { redirect: "manual", signal: AbortSignal.timeout(15_000) };
  return preview ? preview.mf.dispatchFetch(url, options) : fetch(url, options);
};

const unescape = (text) =>
  text.replaceAll("&#43;", "+").replaceAll("&#39;", "'").replaceAll("&#34;", '"').replaceAll("&amp;", "&");

/** The addresses in a page: what it loads, and what it links to. */
function references(html) {
  const loads = [];
  const links = [];
  for (const [tag, name] of html.matchAll(/<([a-z0-9]+)\b[^>]*>/gi)) {
    const attribute = (key) => {
      const match = tag.match(new RegExp(`\\s${key}="([^"]*)"`, "i"));
      return match && unescape(match[1]);
    };
    const src = attribute("src");
    if (src) loads.push(src);
    const href = attribute("href");
    if (href === null) continue;
    // A canonical link names an address; the browser does not fetch it.
    if (name.toLowerCase() === "link" && attribute("rel") !== "canonical") loads.push(href);
    else links.push(href);
  }
  return { loads, links };
}

function visit(url, from) {
  if (!pages.has(url)) {
    pages.set(
      url,
      (async () => {
        const response = await get(url);
        const type = response.headers.get("content-type") ?? "";
        const body = await response.text();
        // A redirect counts too: the site links to final addresses.
        ok(response.status === 200, `${from}: ${url} answers ${response.status}`);
        return { html: type.startsWith("text/html"), css: type.startsWith("text/css"), body };
      })(),
    );
  }
  return pages.get(url);
}

const queue = [];
const queued = new Set();
const enqueue = (url, from) => {
  if (!queued.has(url)) queue.push([url, from]);
  queued.add(url);
};
const fragments = [];

async function check([url, from]) {
  const page = await visit(url, from);
  const { origin } = new URL(url);
  if (page.css) {
    for (const [, target] of page.body.matchAll(/(?:url\(|@import\s+)["']?([^"')\s]+)/g)) {
      ok(target.startsWith("data:") || new URL(target, url).origin === origin, `${url} loads ${target}`);
    }
  }
  if (!page.html) return;
  const { loads, links } = references(page.body);
  for (const target of loads) {
    if (target.startsWith("data:")) continue;
    const resolved = new URL(target, url);
    if (resolved.origin === origin) enqueue(resolved.href, url);
    else problems.push(`${url} loads ${resolved.href} from another host`);
  }
  if (origin === DEMO) return;
  for (const target of links) {
    const resolved = new URL(target, url);
    const hash = decodeURIComponent(resolved.hash.slice(1));
    resolved.hash = "";
    if (resolved.origin !== SITE) {
      external.add(resolved.href);
      continue;
    }
    enqueue(resolved.href, url);
    if (hash) fragments.push([resolved.href, hash, url]);
  }
}

try {
  const sitemap = await (await get(`${SITE}/sitemap.xml`)).text();
  const listed = [...sitemap.matchAll(/<loc>([^<]+)<\/loc>/g)].map((match) => match[1]);
  ok(listed.length > 1, "the sitemap lists no pages");
  enqueue(`${SITE}/`, "start");
  for (const url of listed) enqueue(url, "sitemap.xml");
  enqueue(`${DEMO}/`, "the demo");
  while (queue.length) await Promise.all(queue.splice(0, 8).map(check));
  for (const [url, id, from] of fragments) {
    const { body } = await visit(url, from);
    ok(body.includes(`id="${id}"`), `${from}: ${url} has no #${id}`);
  }

  for (const path of ["/no-such-page", "/concepts/no-such-page"]) {
    const response = await get(SITE + path);
    ok(response.status === 404 && (await response.text()).includes("Page not found"), `${path} is not the 404 page`);
  }
  for (const [path, to] of [
    ["/docs", `${SITE}/#documentation`],
    ["/docs/concepts/tasks/", `${SITE}/concepts/tasks/`],
    ["/demo", `${DEMO}/`],
  ]) {
    const response = await get(SITE + path);
    const location = new URL(response.headers.get("location") ?? "missing:", SITE).href;
    ok(response.status === 302 && location === to, `${path} goes to ${location} (${response.status}), not ${to}`);
  }
  for (const path of ["/delta-agent?go-get=1", "/delta-agent/?go-get=1", "/delta-agent/cmd/delta-agent?go-get=1"]) {
    const response = await get(SITE + path);
    const tagged = (await response.text()).includes(MODULE_TAG);
    ok(response.status === 200 && tagged, `${path} lost the go-import tag (${response.status})`);
  }

  const index = await (await get(`${DEMO}/`)).text();
  const deep = await get(`${DEMO}/tasks/no-such-task`);
  ok(deep.status === 200 && (await deep.text()) === index, "the demo does not serve its index for a deep link");
  for (const origin of [SITE, DEMO]) {
    const { headers } = await get(`${origin}/`);
    const policy = headers.get("content-security-policy") ?? "";
    ok(policy.includes("connect-src 'self'"), `${origin} has no content security policy`);
    ok(!headers.has("set-cookie"), `${origin} sets a cookie`);
  }
} finally {
  await preview?.mf.dispose();
}

for (const problem of problems) console.error(`✗ ${problem}`);
console.log(
  `${queued.size} addresses, ${fragments.length} fragments, ${external.size} external links, ${problems.length} problems`,
);
if (process.argv.includes("--external")) console.log([...external].sort().join("\n"));
process.exitCode = problems.length ? 1 : 0;
