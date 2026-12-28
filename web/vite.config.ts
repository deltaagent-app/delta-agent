import { fileURLToPath } from "node:url";
import { defineConfig, type Plugin } from "vite";
import { astryxStylex } from "@astryxdesign/build/vite";
import { noticesFile, webNotices } from "./scripts/notices.mjs";
import react from "@vitejs/plugin-react";

const rootDir = fileURLToPath(new URL(".", import.meta.url));
// Help reads the glossary from docs/glossary.md, outside this package.
const docsDir = fileURLToPath(new URL("../docs", import.meta.url));

/**
 * A catalogue entry's `description` is context for translators
 * (src/i18n/messages). The bundle keeps only each message; the runtime reads
 * a bare string as well as the full entry.
 */
function catalogueMessagesOnly(): Plugin {
  return {
    name: "delta-agent:catalogue-messages-only",
    enforce: "pre",
    transform(code, id) {
      if (!/\/src\/i18n\/messages\/[^/?]+\.json(\?|$)/.test(id)) return null;
      const entries = JSON.parse(code) as Record<string, unknown>;
      const messages = Object.fromEntries(
        Object.entries(entries).map(([key, entry]) => [
          key,
          entry && typeof entry === "object" && "defaultMessage" in entry
            ? (entry as { defaultMessage: unknown }).defaultMessage
            : entry,
        ]),
      );
      return { code: JSON.stringify(messages), map: null };
    },
  };
}

export default defineConfig({
  plugins: [
    catalogueMessagesOnly(),
    {
      name: "delta-agent:third-party-notices",
      generateBundle(_, bundle) {
        this.emitFile({ type: "asset", fileName: noticesFile, source: webNotices(rootDir, bundle) });
      },
      configureServer(server) {
        server.middlewares.use(`/${noticesFile}`, (_, res) => {
          res.setHeader("Content-Type", "text/plain; charset=utf-8");
          res.end(webNotices(rootDir));
        });
      },
    },
    // Compiles Astryx and product StyleX from source into separate
    // `astryx-base` and `product` layers, and maps `@astryxdesign/core`
    // imports to its source instead of the prebuilt full stylesheet.
    ...astryxStylex({ rootDir }),
    react(),
  ],
  server: {
    port: 5173,
    strictPort: false,
    // Setting allow replaces Vite's default (this package), so name it too.
    fs: { allow: [rootDir, docsDir] },
    proxy: {
      "/api": {
        target: "http://127.0.0.1:8789",
        changeOrigin: false,
      },
    },
  },
  build: {
    outDir: "dist",
    sourcemap: false,
  },
});
