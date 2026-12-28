// Serves the built site and demo in Cloudflare's own runtime (workerd), with
// the Workers' settings and routes read from their cloudflare.config.ts.
//
//   node preview.mjs [port]     https://127.0.0.1:<port>, a self-signed certificate
//
// Requests are routed by host name, as on Cloudflare, so a browser needs the
// real names mapped to this machine:
//   chromium --ignore-certificate-errors --user-data-dir=/tmp/site-preview \
//     --host-resolver-rules="MAP *deltaagent.app:443 127.0.0.1:<port>"
import { existsSync, readFileSync } from "node:fs";
import { stripTypeScriptTypes } from "node:module";
import { fileURLToPath, pathToFileURL } from "node:url";
import { Miniflare } from "miniflare";

const here = fileURLToPath(new URL(".", import.meta.url));

async function staticWorker(name) {
  const { default: config } = await import(`./${name}/cloudflare.config.ts`);
  const { domains = [], triggers = [], ...worker } = config.worker;
  const directory = `${here}out/${name}`;
  if (!existsSync(`${directory}/index.html`)) throw new Error(`${directory} is missing: run scripts/site.sh build`);
  // Miniflare wants code in every Worker; this one only hands on to the files.
  return {
    config: {
      ...worker,
      // Miniflare routes by pattern only: a custom domain is its whole host.
      triggers: [...triggers, ...domains.map((host) => ({ type: "fetch", pattern: `${host}/*`, zone: "deltaagent.app" }))],
      assets: { ...worker.assets, directory },
      env: { ASSETS: { type: "assets" } },
      manifest: {
        mainModule: "index.js",
        modules: { "index.js": { type: "esm", contents: "export default { fetch: (r, env) => env.ASSETS.fetch(r) }" } },
      },
    },
  };
}

// The go-import Worker lives in another repository. GO_IMPORT_WORKER names its
// src/index.ts; without it a stand-in answers its paths, to test the routing.
function goImportWorker() {
  const file = process.env.GO_IMPORT_WORKER;
  const contents = file
    ? stripTypeScriptTypes(readFileSync(file, "utf8"))
    : `export default { fetch: () => new Response('<meta name="go-import" content="deltaagent.app/delta-agent git https://github.com/deltaagent-app/delta-agent.git">', { headers: { "Content-Type": "text/html; charset=utf-8" } }) };`;
  return {
    config: {
      name: "go-import",
      compatibilityDate: "2026-12-17",
      triggers: [{ type: "fetch", pattern: "deltaagent.app/delta-agent*", zone: "deltaagent.app" }],
      manifest: { mainModule: "index.js", modules: { "index.js": { type: "esm", contents } } },
    },
  };
}

export async function startPreview(port = 0) {
  const mf = new Miniflare({
    https: true,
    host: "127.0.0.1",
    port,
    workers: [await staticWorker("site"), await staticWorker("demo"), goImportWorker()],
  });
  return { mf, url: await mf.ready };
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  const { mf, url } = await startPreview(Number(process.argv[2] ?? 8443));
  console.log(`site preview on ${url.origin} (Ctrl+C stops it)`);
  for (const signal of ["SIGINT", "SIGTERM"]) process.once(signal, () => void mf.dispose().then(() => process.exit(0)));
}
