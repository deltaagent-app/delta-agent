import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { webNotices } from "./notices.mjs";

const root = fileURLToPath(new URL("../", import.meta.url));
const chunk = (...names) => ({
  type: "chunk",
  moduleIds: names.map((name) => root + "node_modules/" + name + "/index.js"),
});

test("notices include lazy chunks, nested versions, font licenses and supplemental texts", () => {
  const main = chunk("react", "react-dom", "@astryxdesign/core", "@stylexjs/stylex");
  const lazy = chunk("mermaid", "@mermaid-js/parser", "highlight.js", "recharts", "elkjs",
    "cose-base", "cytoscape-fcose/node_modules/cose-base", "es-toolkit", "dompurify", "react");
  const text = webNotices(root, { main, lazy });
  assert.equal(text, webNotices(root, { lazy, main }));
  assert.equal(text.match(/^===== react /gm).length, 1);
  assert.equal(text.match(/^===== cose-base /gm).length, 2);
  assert(!text.includes(root));
  assert(!text.includes("typescript "));
  for (const file of [
    "@fontsource/inter/LICENSE", "@fontsource/outfit/LICENSE",
    "@fontsource-variable/jetbrains-mono/LICENSE", "react/LICENSE", "react-dom/LICENSE",
    "mermaid/LICENSE", "highlight.js/LICENSE", "recharts/LICENSE", "es-toolkit/NOTICE",
    "dompurify/LICENSE", "dompurify/LICENSE-MPL",
    "mermaid/THIRD_PARTY_NOTICES", "elkjs/LICENSE.md",
  ]) {
    assert(text.includes(readFileSync(root + "node_modules/" + file, "utf8").replaceAll("\r\n", "\n")), file);
  }
  for (const credit of ["Meta Platforms, Inc.", "Wilson Page", "TypeFox GmbH", "Vitaly Puzrin",
    "https://github.com/kieler/elkjs/tree/"]) {
    assert(text.includes(credit), credit);
  }
});
