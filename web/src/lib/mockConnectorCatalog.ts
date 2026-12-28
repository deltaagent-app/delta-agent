/*
 * A slice of the connection catalogue (internal/connectors/catalog.go) for
 * the mock: enough services to exercise every kind of method and field. The
 * real server serves the full list. A text a person reads is the server's
 * word for word, and a guide's steps keep their numbers (a guide may stop
 * early), so the messages `worded` names are the server's:
 * scripts/connectors.test.mjs checks them against en.json. Descriptions may
 * be shorter than the server's.
 */
import type { ConnectionCatalog, ServerMessage } from "./api";

const ALL = ["claude", "codex", "opencode"];
const OPTIONAL_TOKEN = "Optional. Leave it empty to sign in through the agent instead.";

/** The category ids of the server's message keys (categories in catalog.go). */
const CATEGORY_IDS: Record<string, string> = {
  "Code & deploys": "code",
  "Cloud & hosting": "cloud",
  Data: "data",
  "Planning & docs": "planning",
  "Monitoring & analytics": "monitoring",
  Payments: "payments",
  "Web & research": "web",
  Communication: "comms",
  "Home & self-hosted": "home",
};

/**
 * The server's part: gives each text a person reads the `_msg` the server
 * sends with it, under the keys internal/connectors/messages.go defines. The
 * mock builds these keys only because it stands in for the server; the panel
 * reads the `_msg` it is sent and never builds one.
 */
function worded(catalog: ConnectionCatalog): ConnectionCatalog {
  const msg = (code: string): ServerMessage => ({ code });
  return {
    ...catalog,
    templates: catalog.templates.map((template) => {
      const key = `server.connectors.${template.id}`;
      return {
        ...template,
        category_msg: msg(`server.connectors.category.${CATEGORY_IDS[template.category]}`),
        summary_msg: msg(`${key}.summary`),
        about_msg: msg(`${key}.about`),
        methods: template.methods.map((method) => {
          const methodKey = `${key}.${method.id}`;
          return {
            ...method,
            label_msg: msg(`${methodKey}.label`),
            summary_msg: msg(`${methodKey}.summary`),
            ...(method.note ? { note_msg: msg(`${methodKey}.note`) } : {}),
            fields: method.fields.map((field) => {
              const fieldKey = `${methodKey}.${field.key}`;
              const hint = field.hint === OPTIONAL_TOKEN ? "server.connectors.optionalToken" : `${fieldKey}.hint`;
              return {
                ...field,
                label_msg: msg(`${fieldKey}.label`),
                ...(field.hint ? { hint_msg: msg(hint) } : {}),
                ...(field.options
                  ? {
                      options: field.options.map((option) => ({
                        ...option,
                        label_msg: msg(`${fieldKey}.option.${option.value}`),
                      })),
                    }
                  : {}),
              };
            }),
            steps: method.steps.map((step, index) => ({
              ...step,
              text_msg: msg(`${methodKey}.step${index + 1}`),
            })),
          };
        }),
      };
    }),
  };
}

export const MOCK_CONNECTOR_CATALOG: ConnectionCatalog = worded({
  categories: [
    "Code & deploys",
    "Cloud & hosting",
    "Data",
    "Planning & docs",
    "Web & research",
    "Home & self-hosted",
  ],
  templates: [
    {
      id: "github",
      name: "GitHub",
      mark: "GH",
      category: "Code & deploys",
      summary: "Repositories, issues, pull requests and Actions runs.",
      about:
        "GitHub's hosted MCP server lets agents read code, open and review pull requests, work on issues and follow Actions runs, with the rights of the token you give it. The gh CLI is the alternative when you would rather the agent use the shell.",
      connection_name: "github",
      docs_url: "https://github.com/github/github-mcp-server",
      methods: [
        {
          id: "mcp",
          label: "MCP server with a personal access token",
          summary: "GitHub's hosted MCP server, signed in with a fine-grained token.",
          recommended: true,
          kind: "mcp",
          transport: "http",
          url: "https://api.githubcopilot.com/mcp/",
          headers: [
            { name: "Authorization", value: "Bearer {token}" },
            { name: "X-MCP-Readonly", value: "true", when: "readonly" },
          ],
          description:
            "GitHub through its MCP server: repositories, code search, issues, pull requests and Actions runs. Use its tools for GitHub work rather than scraping github.com.",
          fields: [
            {
              key: "token",
              label: "Personal access token",
              type: "secret",
              required: true,
              placeholder: "github_pat_…",
              hint: "Sent as the Authorization header.",
            },
            {
              key: "readonly",
              label: "Read-only",
              type: "toggle",
              hint: "Agents can read code, issues and pull requests but not change anything.",
            },
          ],
          steps: [
            {
              text: "Open GitHub's page for a new fine-grained personal access token.",
              url: "https://github.com/settings/personal-access-tokens/new",
            },
            { text: "Choose the owner and the repositories agents may use, and an expiry date." },
            {
              text: "Under Repository permissions grant Contents, Issues and Pull requests (read and write, or read-only), and Actions (read) to follow workflow runs.",
            },
            { text: "Generate the token and paste it below." },
          ],
          agents: ALL,
        },
        {
          id: "cli",
          label: "Token for the gh CLI",
          summary:
            "Puts GH_TOKEN in the agent's shell, so gh and the REST API work without signing in.",
          kind: "api",
          url: "https://api.github.com",
          env: [{ name: "GH_TOKEN", value: "{token}" }],
          description:
            "GitHub for the gh CLI and the REST API. GH_TOKEN is set in the shell, so gh commands work without signing in.",
          fields: [
            {
              key: "token",
              label: "Personal access token",
              type: "secret",
              required: true,
              placeholder: "github_pat_…",
              hint: "Set as GH_TOKEN in the agent's shell.",
            },
          ],
          steps: [
            {
              text: "Open GitHub's page for a new fine-grained personal access token.",
              url: "https://github.com/settings/personal-access-tokens/new",
            },
            {
              text: "Choose the repositories agents may use, the permissions they need (Contents, Issues, Pull requests) and an expiry date.",
            },
            { text: "Generate the token and paste it below." },
          ],
          requires: "gh",
          agents: ALL,
        },
      ],
    },
    {
      id: "gitlab",
      name: "GitLab",
      mark: "GL",
      category: "Code & deploys",
      summary: "Projects, merge requests, issues and pipelines, on GitLab.com or your own instance.",
      about:
        "Give agents a GitLab access token for the glab CLI and the REST API, so they can open merge requests, read pipelines and work on issues. GitLab's own MCP server is the alternative where your plan offers it.",
      connection_name: "gitlab",
      docs_url: "https://docs.gitlab.com/user/profile/personal_access_tokens/",
      methods: [
        {
          id: "cli",
          label: "Access token for glab and the REST API",
          summary:
            "Puts GITLAB_TOKEN and GITLAB_HOST in the agent's shell, so glab works without signing in.",
          recommended: true,
          kind: "api",
          url: "https://{host}/api/v4",
          env: [
            { name: "GITLAB_TOKEN", value: "{token}" },
            { name: "GITLAB_HOST", value: "{host}" },
          ],
          description:
            "GitLab at {host} for the glab CLI and the REST API. GITLAB_TOKEN and GITLAB_HOST are set in the shell, so glab commands work without signing in.",
          fields: [
            {
              key: "host",
              label: "GitLab host",
              type: "text",
              required: true,
              default: "gitlab.com",
              placeholder: "gitlab.com",
              pattern: "^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$",
              hint: "gitlab.com, or your own instance's host name.",
            },
            {
              key: "token",
              label: "Access token",
              type: "secret",
              required: true,
              placeholder: "glpat-…",
              hint: "Set as GITLAB_TOKEN in the agent's shell.",
            },
          ],
          steps: [
            {
              text: "Open the access token settings of your GitLab user.",
              url: "https://{host}/-/user_settings/personal_access_tokens",
            },
            { text: "Add a token with an expiry date and the api scope (read_api is enough when agents only read)." },
            { text: "Create it and paste it below." },
          ],
          requires: "glab",
          agents: ALL,
        },
      ],
    },
    {
      id: "cloudflare",
      name: "Cloudflare",
      mark: "CF",
      category: "Cloud & hosting",
      summary: "DNS, Workers, R2, D1, Pages and the rest of the Cloudflare API.",
      about:
        "An API token lets agents use the cf CLI, Wrangler and the REST API without signing in. Cloudflare's MCP server is the alternative: two Code Mode tools that search and call the whole Cloudflare API.",
      connection_name: "cloudflare",
      docs_url: "https://developers.cloudflare.com/fundamentals/api/get-started/create-token/",
      methods: [
        {
          id: "cli",
          label: "API token for cf and Wrangler",
          summary: "Puts CLOUDFLARE_API_TOKEN in the agent's shell, which cf, Wrangler and the REST API read.",
          recommended: true,
          kind: "api",
          url: "https://api.cloudflare.com/client/v4",
          env: [
            { name: "CLOUDFLARE_API_TOKEN", value: "{token}" },
            { name: "CLOUDFLARE_ACCOUNT_ID", value: "{account_id}" },
          ],
          description:
            "Cloudflare for the cf CLI, Wrangler and the REST API. CLOUDFLARE_API_TOKEN is set in the shell.",
          fields: [
            {
              key: "token",
              label: "API token",
              type: "secret",
              required: true,
              hint: "Set as CLOUDFLARE_API_TOKEN in the agent's shell.",
            },
            {
              key: "account_id",
              label: "Account ID",
              type: "text",
              placeholder: "0123456789abcdef0123456789abcdef",
              pattern: "^[0-9a-f]{32}$",
              hint: "Optional. On the account's overview page; saves the CLI from asking which account.",
            },
          ],
          steps: [
            {
              text: "Open API Tokens in the Cloudflare dashboard.",
              url: "https://dash.cloudflare.com/profile/api-tokens",
            },
            {
              text: "Create a token from a template such as Edit Cloudflare Workers, or a custom token limited to the accounts, zones and permissions agents need.",
            },
            { text: "Copy the token and paste it below." },
          ],
          requires: "cf or wrangler",
          agents: ALL,
        },
        {
          id: "mcp",
          label: "Cloudflare MCP server",
          summary: "Cloudflare's hosted API server, with a token or signed in through the agent.",
          kind: "mcp",
          transport: "http",
          url: "https://mcp.cloudflare.com/mcp",
          headers: [{ name: "Authorization", value: "Bearer {token}" }],
          description: "Cloudflare through its API MCP server.",
          fields: [{ key: "token", label: "API token", type: "secret", hint: OPTIONAL_TOKEN }],
          steps: [],
          sign_in: true,
          agents: ALL,
        },
      ],
    },
    {
      id: "postgres",
      name: "PostgreSQL",
      mark: "PG",
      category: "Data",
      summary: "Query a database, read its schema and check its health.",
      about:
        "Connect a PostgreSQL database through Postgres MCP Pro, which lists schemas, runs SQL, explains plans and checks index health, or hand agents the connection string for psql. Use a database role with only the rights agents need.",
      connection_name: "postgres",
      docs_url: "https://github.com/crystaldba/postgres-mcp",
      methods: [
        {
          id: "mcp",
          label: "Postgres MCP Pro",
          summary: "A local MCP server, read-only unless you allow writes.",
          recommended: true,
          kind: "mcp",
          transport: "stdio",
          command: "uvx",
          args: [{ value: "postgres-mcp" }, { value: "--access-mode={mode}" }],
          env: [{ name: "DATABASE_URI", value: "{dsn}" }],
          description: "A PostgreSQL database through Postgres MCP Pro ({mode} access).",
          fields: [
            {
              key: "dsn",
              label: "Connection string",
              type: "secret",
              required: true,
              placeholder: "postgresql://agent:password@localhost:5432/app",
              hint: "Passed to the server as DATABASE_URI.",
            },
            {
              key: "mode",
              label: "Access",
              type: "select",
              required: true,
              default: "restricted",
              options: [
                { value: "restricted", label: "Read-only, with time limits" },
                { value: "unrestricted", label: "Read and write" },
              ],
            },
          ],
          steps: [{ text: "Create a database role for agents, read-only unless they must write." }],
          requires: "uvx (uv) and Python 3.12+",
          agents: ALL,
        },
      ],
    },
    {
      id: "linear",
      name: "Linear",
      mark: "LN",
      category: "Planning & docs",
      summary: "Issues, projects, cycles and comments.",
      about:
        "Linear's hosted MCP server lets agents find, create and update issues, projects and comments. Sign in through the agent, or use a personal API key so every agent kind can load it without a browser.",
      connection_name: "linear",
      docs_url: "https://linear.app/docs/mcp",
      methods: [
        {
          id: "mcp",
          label: "Linear MCP server",
          summary: "Linear's hosted MCP server, with an API key or signed in through the agent.",
          recommended: true,
          kind: "mcp",
          transport: "http",
          url: "https://mcp.linear.app/mcp",
          headers: [{ name: "Authorization", value: "Bearer {key}" }],
          description:
            "Linear through its MCP server: find, create and update issues, projects, cycles and comments.",
          fields: [
            {
              key: "key",
              label: "Personal API key",
              type: "secret",
              placeholder: "lin_api_…",
              hint: OPTIONAL_TOKEN,
            },
          ],
          steps: [
            {
              text: "To use a key, open Settings → Security & access and create a personal API key, limited to the teams agents work in.",
              url: "https://linear.app/settings/account/security",
            },
          ],
          sign_in: true,
          agents: ALL,
        },
      ],
    },
    {
      id: "playwright",
      name: "Playwright",
      mark: "PW",
      category: "Web & research",
      summary: "Drive a browser: open pages, click, type and take screenshots.",
      about:
        "Microsoft's Playwright MCP server lets agents drive a browser through its accessibility tree: open pages, click, fill forms, read the page and take screenshots. It can start its own browser or attach to one already running.",
      connection_name: "playwright",
      docs_url: "https://playwright.dev/mcp/introduction",
      methods: [
        {
          id: "mcp",
          label: "Playwright MCP server",
          summary: "A local MCP server; no account needed.",
          recommended: true,
          kind: "mcp",
          transport: "stdio",
          command: "npx",
          args: [
            { value: "-y" },
            { value: "@playwright/mcp@latest" },
            { value: "--headless", when: "headless" },
            { value: "--cdp-endpoint={cdp}" },
          ],
          description:
            "Playwright browser automation: open pages, click, type, read the page's accessibility snapshot and take screenshots.",
          fields: [
            {
              key: "headless",
              label: "Headless",
              type: "toggle",
              default: "true",
              hint: "Run the browser without a window. Off: a window opens on this machine.",
            },
            {
              key: "cdp",
              label: "Attach to a running browser",
              type: "url",
              placeholder: "http://127.0.0.1:9222",
              hint: "Optional. A Chromium browser's DevTools address; agents then use its tabs and sign-ins.",
            },
          ],
          steps: [],
          requires: "npx (Node.js) and Chrome, or a browser Playwright installed",
          agents: ALL,
        },
      ],
    },
    {
      id: "home-assistant",
      name: "Home Assistant",
      mark: "HA",
      category: "Home & self-hosted",
      summary: "Read states and control the devices exposed to Assist.",
      about:
        "Home Assistant's Model Context Protocol Server integration lets agents read the state of your home and control the entities you expose to Assist. The token acts as the user who made it.",
      connection_name: "home-assistant",
      docs_url: "https://www.home-assistant.io/integrations/mcp_server/",
      methods: [
        {
          id: "mcp",
          label: "Home Assistant MCP server",
          summary: "The built-in MCP Server integration with a long-lived access token.",
          recommended: true,
          kind: "mcp",
          transport: "http",
          url: "{url}/api/mcp",
          headers: [{ name: "Authorization", value: "Bearer {token}" }],
          description: "Home Assistant at {url} through its MCP Server integration.",
          fields: [
            {
              key: "url",
              label: "Home Assistant address",
              type: "url",
              required: true,
              default: "http://homeassistant.local:8123",
              placeholder: "http://homeassistant.local:8123",
              hint: "The address this machine reaches Home Assistant on.",
            },
            {
              key: "token",
              label: "Long-lived access token",
              type: "secret",
              required: true,
              hint: "Sent as the Authorization header.",
            },
          ],
          steps: [
            {
              text: "In Home Assistant, add the Model Context Protocol Server integration (Settings → Devices & services → Add integration).",
              url: "{url}/config/integrations/dashboard",
            },
            {
              text: "Choose which entities Assist exposes: those are the ones agents can control.",
              url: "{url}/config/voice-assistants/expose",
            },
            {
              text: "Open your profile's Security tab and create a long-lived access token.",
              url: "{url}/profile/security",
            },
            { text: "Paste the token below." },
          ],
          note: "Agents can control every exposed entity, with the rights of the token's user.",
          agents: ALL,
        },
      ],
    },
  ],
});
