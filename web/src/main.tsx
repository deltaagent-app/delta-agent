// Stylesheets first, in cascade order: the layer order, Astryx's reset and
// source-compiled component styles (see vite.config.ts), the signal-box theme,
// then the panel's own unlayered styles, which override Astryx where they
// meet. See styles/layers.css. Never import the prebuilt astryx.css: the build
// compiles component styles from source, and that stylesheet is a second copy.
import "./styles/layers.css";
import "./styles/fonts";
import "@astryxdesign/core/reset.css";
import "./astryx-themes";
import "./styles/tokens.css";
import "./styles/base.css";
import "./styles/controls.css";
import "./styles/shell.css";
import "./styles/dashboard.css";
import "./styles/lists.css";
import "./styles/task.css";
import "./styles/review.css";
import "./styles/checks.css";
import "./styles/artifacts.css";
import "./styles/overlays.css";
import "./styles/tour.css";
import "./styles/settings.css";
import "./styles/projects.css";
import "./styles/wizard.css";
import "./styles/files.css";
import "./styles/issues.css";
import "./styles/insights.css";
import "./styles/bakeoff.css";
import "./styles/branches.css";
import "./styles/pullrequests.css";
import "./styles/connections.css";
import "./styles/agent.css";
import "./styles/agent-finish.css";
import "./styles/kept-commits.css";
import "./styles/agent-limits.css";
import "./styles/agent-notes.css";
import "./styles/agent-plans.css";
import "./styles/agent-proposals.css";
import "./styles/agent-reports.css";
import "./styles/agent-setup.css";
import "./styles/agent-tasks.css";
import "./styles/agentFiles.css";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import App from "./App";
import { RouterProvider } from "./lib/router";
import { AstryxRoot } from "./lib/astryx";
import { registerServiceWorker } from "./lib/push";
import { initI18n } from "./i18n";
import { isMockMode } from "./lib/api";
import { loadMock } from "./lib/mockLoader";
import { takeSignInToken } from "./lib/signInLink";
import { takeSignInResult } from "./lib/signInResult";

const container = document.getElementById("root");
if (!container) throw new Error("Root element was not found");

// Web Push and notification clicks (public/sw.js); it caches nothing.
registerServiceWorker();

// A single sign-on redirect's outcome (?sign_in_error=, ?sso_linked=1) leaves
// the address bar before the router reads it; the gate or Settings shows it.
takeSignInResult();
// Cache the one-time exchange and strip its fragment before any route
// becomes a return link in the mode switch.
takeSignInToken();

// The message catalogue loads first (at once for English), so the first
// render already speaks the browser's language. In demo mode the fixtures
// load with it: they are a chunk of their own that a real panel never fetches.
void Promise.all([initI18n(), isMockMode() ? loadMock() : null]).then(() =>
  createRoot(container).render(
    <StrictMode>
      <RouterProvider>
        <AstryxRoot>
          <App />
        </AstryxRoot>
      </RouterProvider>
    </StrictMode>,
  ),
);
