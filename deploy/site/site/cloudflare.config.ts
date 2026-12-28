import { defineConfig, triggers } from "cf/config";

// The home page and documentation, as static files with no Worker code.
//
// The go-import Worker owns the hostname (its custom domain holds the DNS
// record and certificate) and has the route deltaagent.app/delta-agent*. Both
// routes match a module path; Cloudflare takes the more specific one, so that
// Worker keeps it. Without its route this one would take the module path too:
// deploy that one first (docs/development.md, "The public website").
export default defineConfig({
  worker: {
    name: "deltaagent-app-site",
    compatibilityDate: "2026-12-17",
    assets: { htmlHandling: "auto-trailing-slash", notFoundHandling: "404-page" },
    triggers: [triggers.fetch({ pattern: "deltaagent.app/*", zone: "deltaagent.app" })],
    workersDev: false,
    previewUrls: false,
  },
});
