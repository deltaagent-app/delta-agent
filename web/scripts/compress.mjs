#!/usr/bin/env node
// Pre-compresses the Vite build's text files into .br and .gz siblings
// (npm run build, after vite build). internal/api serves a sibling when the
// browser accepts its encoding, so the embedded SPA ships compressed with no
// work per request. Images and fonts are already compressed and are skipped.

import { noticesFile } from "./notices.mjs";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { extname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { brotliCompressSync, constants, gzipSync } from "node:zlib";

const TEXT_EXTENSIONS = new Set([
  ".css",
  ".html",
  ".js",
  ".json",
  ".map",
  ".mjs",
  ".svg",
  ".txt",
  ".webmanifest",
  ".xml",
]);

function walk(dir) {
  const files = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) files.push(...walk(path));
    else if (entry.isFile()) files.push(path);
  }
  return files;
}

const dist = fileURLToPath(new URL("../dist", import.meta.url));
let count = 0;
for (const file of walk(dist)) {
  // The Go builder replaces this file with the combined notices. A compressed
  // web-only sibling would take precedence over it in internal/api.
  if (file === join(dist, noticesFile)) continue;
  if (!TEXT_EXTENSIONS.has(extname(file))) continue;
  const raw = readFileSync(file);
  writeFileSync(
    `${file}.br`,
    brotliCompressSync(raw, { params: { [constants.BROTLI_PARAM_QUALITY]: 10 } }),
  );
  writeFileSync(`${file}.gz`, gzipSync(raw, { level: 9 }));
  count++;
}
console.log(`compress: ${count} text files written as .br and .gz`);
