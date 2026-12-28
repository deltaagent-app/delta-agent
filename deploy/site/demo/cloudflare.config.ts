import { defineConfig } from "cf/config";

// The demo (npm run build:demo), as static files with no Worker code. It has a
// host of its own because the panel uses addresses from the root (/assets,
// /icon.svg, /tasks/…), and so that its storage is apart from the site's. The
// custom domain creates the DNS record and certificate.
export default defineConfig({
  worker: {
    name: "deltaagent-app-demo",
    compatibilityDate: "2026-12-17",
    assets: { htmlHandling: "auto-trailing-slash", notFoundHandling: "single-page-application" },
    domains: ["demo.deltaagent.app"],
    workersDev: false,
    previewUrls: false,
  },
});
