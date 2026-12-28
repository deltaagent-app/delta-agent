// Vite runs in a Node-only job. The Go builder adds its part just before embed.
import { readFileSync, readdirSync } from "node:fs";
import { join, relative, sep } from "node:path";

export const noticesFile = "THIRD-PARTY-NOTICES.txt";
const read = (file) => readFileSync(file, "utf8").replaceAll("\r\n", "\n");
const json = (file) => JSON.parse(read(file));

// These npm packages omit their root LICENSE or contain pre-bundled code.
// Recheck the upstream files and the core .mjs source maps on each upgrade.
const supplements = {
  "@astryxdesign/core": ["0.7.19", "astryx.txt"],
  "@stylexjs/stylex": ["0.19.2", "stylex.txt"],
  "mermaid": ["12.4.1", "mermaid.txt"],
  "@mermaid-js/parser": ["2.0.1", "mermaid-parser.txt"],
};

function packageNotice(root, dir, locked) {
  const path = join(root, dir);
  const { name, version, license } = json(join(path, "package.json"));
  if (!locked || locked.version !== version || !dir.endsWith(`node_modules/${name}`)) {
    throw new Error(`${dir} does not match package-lock.json. Run npm ci.`);
  }

  const files = readdirSync(path)
    .filter((file) => /^(licen[cs]e|copying|notice|third_party_notices|patents)(-[-\w]+)?(\.(md|txt))?$/i.test(file))
    .sort();
  const upstream = name === "@astryxdesign/core" || name === "@stylexjs/stylex";
  if (!upstream && !files.some((file) => /^(licen[cs]e|copying)/i.test(file))) {
    throw new Error(`Missing license for ${dir}`);
  }
  const texts = files.map((file) => {
    const text = read(join(path, file));
    // Only the preload helpers ship, not the Vite CLI's dependency tree.
    return name === "vite" ? text.split("# Licenses of bundled dependencies")[0] : text;
  });
  if (supplements[name]) {
    const [reviewed, file] = supplements[name];
    if (version !== reviewed) throw new Error(`Review notices for ${name} ${version} in web/scripts/notices.mjs`);
    if (name === "@astryxdesign/core") texts.push("Copyright (c) Meta Platforms, Inc. and affiliates.");
    texts.push(read(join(root, "scripts/notices", file)));
  }
  if (name === "@mermaid-js/parser") {
    // Identical Apache license to the embedded Chevrotain 13.2.0 packages.
    const types = join(root, "node_modules/@chevrotain/types");
    if (json(join(types, "package.json")).version !== "13.2.0") throw new Error("Review Chevrotain notices");
    texts.push(
      "chevrotain, @chevrotain/gast, @chevrotain/regexp-to-ast and @chevrotain/utils 13.2.0",
      read(join(types, "LICENSE.txt")),
    );
  }
  if (name === "@formatjs/icu-messageformat-parser") {
    texts.push("Unicode and CLDR data", read(join(root, "scripts/notices/unicode.txt")));
  }
  if (name === "elkjs") {
    // EPL-2.0 section 3.1: say where the source code is.
    texts.unshift(
      `Used under the Eclipse Public License 2.0. Source code: https://github.com/kieler/elkjs/tree/${version}`,
      "Copyright (c) 2017, 2021 Kiel University and others.",
    );
  }
  if (name === "dompurify") {
    texts.push(
      "DOMPurify (c) Cure53 and other contributors", "Babel helpers and regenerator runtime",
      read(join(root, "node_modules/@babel/helpers/LICENSE")),
    );
  }
  if (!texts.length || texts.some((text) => !text?.trim())) throw new Error(`Missing license for ${dir}`);
  const family = name.startsWith("@fontsource") ? json(join(path, "metadata.json")).family : "";
  const label = [family, `${name} ${version}`, license].filter(Boolean).join(" — ");
  return [label, texts.join("\n\n")];
}

export function webNotices(root, bundle) {
  const { packages } = json(join(root, "package-lock.json"));
  // Virtual runtime helpers have no node_modules path. Font CSS can disappear
  // from chunk.modules when Vite extracts it into a separate stylesheet.
  const dirs = new Set(["node_modules/vite", "node_modules/rolldown"]);
  for (const [dir, pkg] of Object.entries(packages)) {
    if (dir.startsWith("node_modules/@fontsource") || (!bundle && dir && !pkg.dev)) dirs.add(dir);
  }
  if (bundle) {
    for (const item of Object.values(bundle)) {
      for (const id of item.type === "chunk" ? item.moduleIds : item.originalFileNames) {
        const file = relative(root, id.replace(/^\0/, "")).split(sep).join("/");
        const match = file.match(/^(node_modules\/(?:.*\/node_modules\/)?(?:@[^/]+\/)?[^/]+)\//);
        if (match) dirs.add(match[1]);
      }
    }
  }
  const entries = [...dirs].sort().map((dir) => packageNotice(root, dir, packages[dir]));
  return [
    "Delta Agent third-party notices",
    bundle ? "Web UI and fonts" : "Development preview of web runtime packages and fonts",
    entries.map(([label]) => label).join("\n"),
    ...entries.map(([label, text]) => `===== ${label} =====\n\n${text}`),
  ].join("\n\n") + "\n";
}
