package connectors

// The catalogue. Order is display order: categories first appear in the order
// below, and the UI filters by category. Within a category, entries go from
// broadest to most specialised, so the list reads as widely useful services
// rather than one person's tool belt. Keep a template's endpoint, package
// and token page in step with the service's own documentation (DocsURL); the
// tests check every template against Delta Agent's connection rules, not
// against the service. The UI draws each service's logo or glyph by template
// ID (web/src/components/ServiceIcon.tsx); a new ID without one there shows
// its Mark. Every text a person reads is also a message of the panel's
// catalogue, keyed by the ids and step numbers that lead to it (messages.go):
// a renamed id or a reordered guide re-keys its texts and loses their
// translations. Run `make messages` after changing any text.

// Categories, in display order.
const (
	CategoryCode       = "Code & deploys"
	CategoryCloud      = "Cloud & hosting"
	CategoryData       = "Data"
	CategoryPlanning   = "Planning & docs"
	CategoryMonitoring = "Monitoring & analytics"
	CategoryPayments   = "Payments"
	CategoryWeb        = "Web & research"
	CategoryComms      = "Communication"
	CategoryHome       = "Home & self-hosted"
)

// categories are the categories in display order, each with the id its
// message key uses (server.connectors.category.<id>).
var categories = []struct{ id, name string }{
	{"code", CategoryCode}, {"cloud", CategoryCloud}, {"data", CategoryData},
	{"planning", CategoryPlanning}, {"monitoring", CategoryMonitoring},
	{"payments", CategoryPayments}, {"web", CategoryWeb}, {"comms", CategoryComms},
	{"home", CategoryHome},
}

// Categories lists every category in display order.
func Categories() []string {
	out := make([]string, len(categories))
	for i, c := range categories {
		out[i] = c.name
	}
	return out
}

const (
	hostPattern = `^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`
	// optionalToken is the hint of a credential a sign-in method may leave
	// empty; every field with it shares one message (msgOptionalToken).
	optionalToken = "Optional. Leave it empty to sign in through the agent instead."
)

// secretField is a required credential field.
func secretField(key, label, placeholder, hint string) Field {
	return Field{Key: key, Label: label, Type: FieldSecret, Required: true, Placeholder: placeholder, Hint: hint}
}

var catalog = []Template{
	// ── Code & deploys ──────────────────────────────────────────────────
	{
		ID: "github", Name: "GitHub", Mark: "GH", Category: CategoryCode,
		Summary:        "Repositories, issues, pull requests and Actions runs.",
		About:          "GitHub's hosted MCP server lets agents read code, open and review pull requests, work on issues and follow Actions runs, with the rights of the token you give it. The gh CLI is the alternative when you would rather the agent use the shell.",
		ConnectionName: "github",
		DocsURL:        "https://github.com/github/github-mcp-server",
		Methods: []Method{
			{
				ID: "mcp", Label: "MCP server with a personal access token", Recommended: true,
				Summary: "GitHub's hosted MCP server, signed in with a fine-grained token.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL: "https://api.githubcopilot.com/mcp/",
				Headers: []Entry{
					{Name: "Authorization", Value: "Bearer {token}"},
					{Name: "X-MCP-Readonly", Value: "true", When: "readonly"},
				},
				Description: "GitHub through its MCP server: repositories, code search, issues, pull requests and Actions runs. Use its tools for GitHub work rather than scraping github.com.",
				Fields: []Field{
					secretField("token", "Personal access token", "github_pat_…", "Sent as the Authorization header."),
					{Key: "readonly", Label: "Read-only", Type: FieldToggle, Hint: "Agents can read code, issues and pull requests but not change anything."},
				},
				Steps: []Step{
					{Text: "Open GitHub's page for a new fine-grained personal access token.", URL: "https://github.com/settings/personal-access-tokens/new"},
					{Text: "Choose the owner and the repositories agents may use, and an expiry date."},
					{Text: "Under Repository permissions grant Contents, Issues and Pull requests (read and write, or read-only), and Actions (read) to follow workflow runs."},
					{Text: "Generate the token and paste it below."},
				},
			},
			{
				ID: "cli", Label: "Token for the gh CLI",
				Summary:     "Puts GH_TOKEN in the agent's shell, so gh and the REST API work without signing in.",
				Kind:        KindAPI,
				URL:         "https://api.github.com",
				Env:         []Entry{{Name: "GH_TOKEN", Value: "{token}"}},
				Description: "GitHub for the gh CLI and the REST API. GH_TOKEN is set in the shell, so gh commands work without signing in.",
				Fields: []Field{
					secretField("token", "Personal access token", "github_pat_…", "Set as GH_TOKEN in the agent's shell."),
				},
				Steps: []Step{
					{Text: "Open GitHub's page for a new fine-grained personal access token.", URL: "https://github.com/settings/personal-access-tokens/new"},
					{Text: "Choose the repositories agents may use, the permissions they need (Contents, Issues, Pull requests) and an expiry date."},
					{Text: "Generate the token and paste it below."},
				},
				Requires: "gh",
			},
		},
	},
	{
		ID: "gitlab", Name: "GitLab", Mark: "GL", Category: CategoryCode,
		Summary:        "Projects, merge requests, issues and pipelines, on GitLab.com or your own instance.",
		About:          "Give agents a GitLab access token for the glab CLI and the REST API, so they can open merge requests, read pipelines and work on issues. GitLab's own MCP server is the alternative where your plan offers it.",
		ConnectionName: "gitlab",
		DocsURL:        "https://docs.gitlab.com/user/profile/personal_access_tokens/",
		Methods: []Method{
			{
				ID: "cli", Label: "Access token for glab and the REST API", Recommended: true,
				Summary: "Puts GITLAB_TOKEN and GITLAB_HOST in the agent's shell, so glab works without signing in.",
				Kind:    KindAPI,
				URL:     "https://{host}/api/v4",
				Env: []Entry{
					{Name: "GITLAB_TOKEN", Value: "{token}"},
					{Name: "GITLAB_HOST", Value: "{host}"},
				},
				Description: "GitLab at {host} for the glab CLI and the REST API. GITLAB_TOKEN and GITLAB_HOST are set in the shell, so glab commands (merge requests, issues, pipelines) work without signing in.",
				Fields: []Field{
					{Key: "host", Label: "GitLab host", Type: FieldText, Required: true, Default: "gitlab.com", Placeholder: "gitlab.com", Pattern: hostPattern, Hint: "gitlab.com, or your own instance's host name."},
					secretField("token", "Access token", "glpat-…", "Set as GITLAB_TOKEN in the agent's shell."),
				},
				Steps: []Step{
					{Text: "Open the access token settings of your GitLab user.", URL: "https://{host}/-/user_settings/personal_access_tokens"},
					{Text: "Add a token with an expiry date and the api scope (read_api is enough when agents only read)."},
					{Text: "Create it and paste it below."},
				},
				Requires: "glab",
			},
			{
				ID: "mcp", Label: "GitLab MCP server (beta)",
				Summary: "GitLab's own MCP server, signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://{host}/api/v4/mcp",
				Description: "GitLab at {host} through its MCP server: issues, merge requests, pipelines and search.",
				Fields: []Field{
					{Key: "host", Label: "GitLab host", Type: FieldText, Required: true, Default: "gitlab.com", Placeholder: "gitlab.com", Pattern: hostPattern, Hint: "gitlab.com, or your own instance's host name."},
				},
				Steps: []Step{
					{Text: "Check that MCP is turned on for your top-level group (GitLab.com) or instance (self-managed). It comes with GitLab Duo.", URL: "https://docs.gitlab.com/user/model_context_protocol/mcp_server/"},
				},
				SignIn: true,
				Note:   "Beta, and only on plans with GitLab Duo.",
			},
		},
	},
	{
		ID: "vercel", Name: "Vercel", Mark: "VC", Category: CategoryCode,
		Summary:        "Projects, deployments, build logs and domains.",
		About:          "Vercel's MCP server lets agents look up projects and deployments, read build and runtime logs and search Vercel's docs. A token for the Vercel CLI is the alternative for scripted deploys.",
		ConnectionName: "vercel",
		DocsURL:        "https://vercel.com/docs/agent-resources/vercel-mcp",
		Methods: []Method{
			{
				ID: "mcp", Label: "Vercel MCP server", Recommended: true,
				Summary: "Vercel's hosted MCP server, signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.vercel.com",
				Description: "Vercel through its MCP server: projects, deployments, build and runtime logs, domains and the Vercel docs.",
				Fields:      []Field{},
				Steps:       []Step{},
				SignIn:      true,
			},
			{
				ID: "cli", Label: "Token for the Vercel CLI",
				Summary:     "Puts VERCEL_TOKEN in the agent's shell for the vercel CLI and the REST API.",
				Kind:        KindAPI,
				URL:         "https://api.vercel.com",
				Env:         []Entry{{Name: "VERCEL_TOKEN", Value: "{token}"}},
				Description: "Vercel for the vercel CLI and the REST API. VERCEL_TOKEN is set in the shell; pass it as --token \"$VERCEL_TOKEN\", or as a Bearer token to the API.",
				Fields: []Field{
					secretField("token", "Access token", "", "Set as VERCEL_TOKEN in the agent's shell."),
				},
				Steps: []Step{
					{Text: "Open Account Settings → Tokens.", URL: "https://vercel.com/account/tokens"},
					{Text: "Create a token scoped to the team agents work in, with an expiry date."},
					{Text: "Copy it and paste it below."},
				},
				Requires: "vercel",
			},
		},
	},

	// ── Cloud & hosting ─────────────────────────────────────────────────
	{
		ID: "aws", Name: "AWS", Mark: "AW", Category: CategoryCloud,
		Summary:        "The aws CLI and SDKs as an IAM user of your choosing.",
		About:          "Access keys of an IAM user let agents use the aws CLI and the AWS SDKs. Give that user only the policies agents need: every program an agent starts sees the keys, the project's own app included.",
		ConnectionName: "aws",
		DocsURL:        "https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-envvars.html",
		Methods: []Method{
			{
				ID: "cli", Label: "Access keys for the aws CLI", Recommended: true,
				Summary: "Puts AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_REGION in the agent's shell.",
				Kind:    KindAPI,
				Env: []Entry{
					{Name: "AWS_ACCESS_KEY_ID", Value: "{key_id}"},
					{Name: "AWS_SECRET_ACCESS_KEY", Value: "{secret}"},
					{Name: "AWS_REGION", Value: "{region}"},
				},
				Description: "AWS for the aws CLI and SDKs, as the IAM user whose access keys are set in the shell (AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY). The default region is {region}.",
				Fields: []Field{
					secretField("key_id", "Access key ID", "AKIA…", "Set as AWS_ACCESS_KEY_ID."),
					secretField("secret", "Secret access key", "", "Set as AWS_SECRET_ACCESS_KEY."),
					{Key: "region", Label: "Region", Type: FieldText, Required: true, Default: "eu-central-1", Placeholder: "eu-central-1", Pattern: `^[a-z]{2}(-[a-z]+)+-[0-9]$`, Hint: "Set as AWS_REGION."},
				},
				Steps: []Step{
					{Text: "In IAM, create a user for agents and attach only the policies they need.", URL: "https://console.aws.amazon.com/iam/home#/users"},
					{Text: "Under the user's Security credentials, create an access key for the command line."},
					{Text: "Paste the access key ID and the secret access key below."},
				},
				Requires: "aws",
			},
		},
	},
	{
		ID: "cloudflare", Name: "Cloudflare", Mark: "CF", Category: CategoryCloud,
		Summary:        "DNS, Workers, R2, D1, Pages and the rest of the Cloudflare API.",
		About:          "An API token lets agents use the cf CLI, Wrangler and the REST API without signing in. Cloudflare's MCP server is the alternative: two Code Mode tools that search and call the whole Cloudflare API.",
		ConnectionName: "cloudflare",
		DocsURL:        "https://developers.cloudflare.com/fundamentals/api/get-started/create-token/",
		Methods: []Method{
			{
				ID: "cli", Label: "API token for cf and Wrangler", Recommended: true,
				Summary: "Puts CLOUDFLARE_API_TOKEN in the agent's shell, which cf, Wrangler and the REST API read.",
				Kind:    KindAPI,
				URL:     "https://api.cloudflare.com/client/v4",
				Env: []Entry{
					{Name: "CLOUDFLARE_API_TOKEN", Value: "{token}"},
					{Name: "CLOUDFLARE_ACCOUNT_ID", Value: "{account_id}"},
				},
				Description: "Cloudflare for the cf CLI, Wrangler and the REST API. CLOUDFLARE_API_TOKEN is set in the shell (and CLOUDFLARE_ACCOUNT_ID when it was given), so cf and wrangler work without signing in. Prefer cf for Cloudflare work.",
				Fields: []Field{
					secretField("token", "API token", "", "Set as CLOUDFLARE_API_TOKEN in the agent's shell."),
					{Key: "account_id", Label: "Account ID", Type: FieldText, Placeholder: "0123456789abcdef0123456789abcdef", Pattern: `^[0-9a-f]{32}$`, Hint: "Optional. On the account's overview page; saves the CLI from asking which account."},
				},
				Steps: []Step{
					{Text: "Open API Tokens in the Cloudflare dashboard.", URL: "https://dash.cloudflare.com/profile/api-tokens"},
					{Text: "Create a token from a template such as Edit Cloudflare Workers, or a custom token limited to the accounts, zones and permissions agents need."},
					{Text: "Copy the token and paste it below."},
				},
				Requires: "cf or wrangler",
			},
			{
				ID: "mcp", Label: "Cloudflare MCP server",
				Summary: "Cloudflare's hosted API server, with a token or signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.cloudflare.com/mcp",
				Headers:     []Entry{{Name: "Authorization", Value: "Bearer {token}"}},
				Description: "Cloudflare through its API MCP server: search the Cloudflare API and run calls against it (DNS, Workers, R2, D1, Zero Trust and the rest) with two Code Mode tools.",
				Fields: []Field{
					{Key: "token", Label: "API token", Type: FieldSecret, Hint: optionalToken},
				},
				Steps: []Step{
					{Text: "To use a token, create one under API Tokens with the permissions agents need.", URL: "https://dash.cloudflare.com/profile/api-tokens"},
				},
				SignIn: true,
			},
		},
	},
	{
		ID: "hetzner", Name: "Hetzner Cloud", Mark: "HZ", Category: CategoryCloud,
		Summary:        "Servers, volumes, firewalls and networks.",
		About:          "A Hetzner Cloud API token lets agents use the hcloud CLI and the REST API for one project: list and resize servers, manage firewalls, volumes and snapshots.",
		ConnectionName: "hetzner",
		DocsURL:        "https://docs.hetzner.cloud/",
		Methods: []Method{
			{
				ID: "cli", Label: "API token for hcloud", Recommended: true,
				Summary:     "Puts HCLOUD_TOKEN in the agent's shell for the hcloud CLI and the REST API.",
				Kind:        KindAPI,
				URL:         "https://api.hetzner.cloud/v1",
				Env:         []Entry{{Name: "HCLOUD_TOKEN", Value: "{token}"}},
				Description: "Hetzner Cloud for the hcloud CLI and the REST API: servers, volumes, firewalls, networks and snapshots. HCLOUD_TOKEN is set in the shell; send it as a Bearer token to the API.",
				Fields: []Field{
					secretField("token", "API token", "", "Set as HCLOUD_TOKEN in the agent's shell."),
				},
				Steps: []Step{
					{Text: "Open your project in the Hetzner Cloud Console.", URL: "https://console.hetzner.cloud/projects"},
					{Text: "Under Security → API tokens, generate a token: Read, or Read & Write when agents change things."},
					{Text: "Copy it and paste it below."},
				},
				Requires: "hcloud",
			},
		},
	},

	// ── Data ────────────────────────────────────────────────────────────
	{
		ID: "postgres", Name: "PostgreSQL", Mark: "PG", Category: CategoryData,
		Summary:        "Query a database, read its schema and check its health.",
		About:          "Connect a PostgreSQL database through Postgres MCP Pro, which lists schemas, runs SQL, explains plans and checks index health, or hand agents the connection string for psql. Use a database role with only the rights agents need.",
		ConnectionName: "postgres",
		DocsURL:        "https://github.com/crystaldba/postgres-mcp",
		Methods: []Method{
			{
				ID: "mcp", Label: "Postgres MCP Pro", Recommended: true,
				Summary: "A local MCP server, read-only unless you allow writes.",
				Kind:    KindMCP, Transport: TransportStdio,
				Command: "uvx",
				Args: []Arg{
					{Value: "postgres-mcp"},
					{Value: "--access-mode={mode}"},
				},
				Env:         []Entry{{Name: "DATABASE_URI", Value: "{dsn}"}},
				Description: "A PostgreSQL database through Postgres MCP Pro ({mode} access): list schemas and tables, run SQL, explain query plans and check database health.",
				Fields: []Field{
					secretField("dsn", "Connection string", "postgresql://agent:password@localhost:5432/app", "Passed to the server as DATABASE_URI."),
					{Key: "mode", Label: "Access", Type: FieldSelect, Required: true, Default: "restricted", Options: []Option{
						{Value: "restricted", Label: "Read-only, with time limits"},
						{Value: "unrestricted", Label: "Read and write"},
					}},
				},
				Steps: []Step{
					{Text: "Create a database role for agents, read-only unless they must write."},
					{Text: "Paste its connection string below."},
				},
				Requires: "uvx (uv) and Python 3.12+",
			},
			{
				ID: "cli", Label: "Connection string for psql",
				Summary:     "Puts AGENT_DATABASE_URL in the agent's shell, apart from the project's own DATABASE_URL.",
				Kind:        KindAPI,
				Env:         []Entry{{Name: "AGENT_DATABASE_URL", Value: "{dsn}"}},
				Description: "A PostgreSQL database. AGENT_DATABASE_URL holds its connection string, so psql \"$AGENT_DATABASE_URL\" connects. It is kept apart from the project's own DATABASE_URL.",
				Fields: []Field{
					secretField("dsn", "Connection string", "postgresql://agent:password@localhost:5432/app", "Set as AGENT_DATABASE_URL in the agent's shell."),
				},
				Steps: []Step{
					{Text: "Create a database role for agents, read-only unless they must write."},
					{Text: "Paste its connection string below."},
				},
				Requires: "psql",
			},
		},
	},
	{
		ID: "supabase", Name: "Supabase", Mark: "SB", Category: CategoryData,
		Summary:        "Tables, SQL, migrations, logs and edge functions.",
		About:          "Supabase's hosted MCP server lets agents design tables, run SQL, apply migrations, read logs and manage edge functions. Limit it to one project and keep the database read-only unless agents must write.",
		ConnectionName: "supabase",
		DocsURL:        "https://supabase.com/docs/guides/ai-tools/mcp",
		Methods: []Method{
			{
				ID: "mcp", Label: "Supabase MCP server", Recommended: true,
				Summary: "Supabase's hosted MCP server, with a token or signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL: "https://mcp.supabase.com/mcp",
				Query: []Entry{
					{Name: "project_ref", Value: "{project_ref}"},
					{Name: "read_only", Value: "true", When: "read_only"},
				},
				Headers:     []Entry{{Name: "Authorization", Value: "Bearer {token}"}},
				Description: "Supabase through its MCP server: tables and SQL, migrations, logs, edge functions and project settings.",
				Fields: []Field{
					{Key: "project_ref", Label: "Project ref", Type: FieldText, Placeholder: "abcdefghijklmnopqrst", Pattern: `^[a-z0-9]{20}$`, Hint: "Optional. Limits agents to one project; find it under Project Settings → General."},
					{Key: "read_only", Label: "Read-only database", Type: FieldToggle, Default: "true", Hint: "Queries run as a read-only Postgres user."},
					{Key: "token", Label: "Personal access token", Type: FieldSecret, Placeholder: "sbp_…", Hint: optionalToken},
				},
				Steps: []Step{
					{Text: "To use a token, create one under Account → Access Tokens, scoped to the project if you can.", URL: "https://supabase.com/dashboard/account/tokens"},
				},
				SignIn: true,
			},
		},
	},

	// ── Planning & docs ─────────────────────────────────────────────────
	{
		ID: "notion", Name: "Notion", Mark: "NO", Category: CategoryPlanning,
		Summary:        "Search, read and write pages and databases.",
		About:          "Notion's hosted MCP server lets agents search, read, create and update the pages and databases the signed-in user can see. An internal integration token is the alternative when the agent cannot sign in.",
		ConnectionName: "notion",
		DocsURL:        "https://developers.notion.com/docs/mcp",
		Methods: []Method{
			{
				ID: "mcp", Label: "Notion MCP server", Recommended: true,
				Summary: "Notion's hosted MCP server, signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.notion.com/mcp",
				Description: "Notion through its MCP server: search, read, create and update pages and databases the signed-in user can see.",
				Fields:      []Field{},
				Steps:       []Step{},
				SignIn:      true,
			},
			{
				ID: "token", Label: "Internal integration token",
				Summary: "Notion's local MCP server, limited to the pages you share with the integration.",
				Kind:    KindMCP, Transport: TransportStdio,
				Command:     "npx",
				Args:        []Arg{{Value: "-y"}, {Value: "@notionhq/notion-mcp-server"}},
				Env:         []Entry{{Name: "NOTION_TOKEN", Value: "{token}"}},
				Description: "Notion pages and databases shared with the agents' integration: search, read, create and update them.",
				Fields: []Field{
					secretField("token", "Internal integration secret", "ntn_…", "Passed to the server as NOTION_TOKEN."),
				},
				Steps: []Step{
					{Text: "Create an internal integration for your workspace.", URL: "https://www.notion.so/profile/integrations"},
					{Text: "Copy its Internal Integration Secret and paste it below."},
					{Text: "In Notion, add the integration to each page or database agents need (••• → Connections)."},
				},
				Requires: "npx (Node.js)",
				Note:     "Notion now favours its hosted server; this local one may lag behind it.",
			},
		},
	},
	{
		ID: "atlassian", Name: "Jira & Confluence", Mark: "JC", Category: CategoryPlanning,
		Summary:        "Jira issues and Confluence pages through Atlassian's Rovo MCP server.",
		About:          "Atlassian's Rovo MCP server lets agents search, read, create and update Jira issues and Confluence pages, with the permissions of the Atlassian account that signs in.",
		ConnectionName: "atlassian",
		DocsURL:        "https://developer.atlassian.com/cloud/rovo-mcp/guides/getting-started/",
		Methods: []Method{
			{
				ID: "mcp", Label: "Atlassian Rovo MCP server", Recommended: true,
				Summary: "Atlassian's hosted MCP server, signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.atlassian.com/v2/mcp",
				Description: "Jira and Confluence through Atlassian's Rovo MCP server: search, read, create and update issues and pages with the signed-in user's permissions.",
				Fields:      []Field{},
				Steps:       []Step{},
				SignIn:      true,
				Note:        "Atlassian Cloud only.",
			},
		},
	},
	{
		ID: "linear", Name: "Linear", Mark: "LN", Category: CategoryPlanning,
		Summary:        "Issues, projects, cycles and comments.",
		About:          "Linear's hosted MCP server lets agents find, create and update issues, projects and comments. Sign in through the agent, or use a personal API key so every agent kind can load it without a browser.",
		ConnectionName: "linear",
		DocsURL:        "https://linear.app/docs/mcp",
		Methods: []Method{
			{
				ID: "mcp", Label: "Linear MCP server", Recommended: true,
				Summary: "Linear's hosted MCP server, with an API key or signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.linear.app/mcp",
				Headers:     []Entry{{Name: "Authorization", Value: "Bearer {key}"}},
				Description: "Linear through its MCP server: find, create and update issues, projects, cycles and comments.",
				Fields: []Field{
					{Key: "key", Label: "Personal API key", Type: FieldSecret, Placeholder: "lin_api_…", Hint: optionalToken},
				},
				Steps: []Step{
					{Text: "To use a key, open Settings → Security & access and create a personal API key, limited to the teams agents work in.", URL: "https://linear.app/settings/account/security"},
				},
				SignIn: true,
			},
		},
	},

	// ── Monitoring & analytics ──────────────────────────────────────────
	{
		ID: "sentry", Name: "Sentry", Mark: "SE", Category: CategoryMonitoring,
		Summary:        "Issues, events, stack traces and releases.",
		About:          "Sentry's MCP server lets agents search issues and events, read stack traces and releases, and ask Seer for a root cause. Use an auth token with the local server for self-hosted Sentry or when the agent cannot sign in.",
		ConnectionName: "sentry",
		DocsURL:        "https://docs.sentry.io/product/sentry-mcp/",
		Methods: []Method{
			{
				ID: "mcp", Label: "Sentry MCP server", Recommended: true,
				Summary: "Sentry's hosted MCP server for sentry.io, signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.sentry.dev/mcp",
				Description: "Sentry through its MCP server: search issues and events, read stack traces, releases and performance data, and ask Seer for a root cause.",
				Fields:      []Field{},
				Steps:       []Step{},
				SignIn:      true,
			},
			{
				ID: "token", Label: "Auth token (also self-hosted)",
				Summary: "Sentry's local MCP server with a user auth token.",
				Kind:    KindMCP, Transport: TransportStdio,
				Command: "npx",
				Args:    []Arg{{Value: "-y"}, {Value: "@sentry/mcp-server@latest"}},
				Env: []Entry{
					{Name: "SENTRY_ACCESS_TOKEN", Value: "{token}"},
					{Name: "SENTRY_HOST", Value: "{host}"},
				},
				Description: "Sentry through its MCP server: search issues and events, read stack traces, releases and performance data.",
				Fields: []Field{
					secretField("token", "User auth token", "sntryu_…", "Passed to the server as SENTRY_ACCESS_TOKEN."),
					{Key: "host", Label: "Self-hosted host", Type: FieldText, Placeholder: "sentry.example.com", Pattern: hostPattern, Hint: "Only for self-hosted Sentry; leave empty for sentry.io."},
				},
				Steps: []Step{
					{Text: "Open User Auth Tokens in Sentry.", URL: "https://sentry.io/settings/account/api/auth-tokens/"},
					{Text: "Create a token with org:read, project:read, project:write, team:read, team:write and event:write."},
					{Text: "Copy it and paste it below."},
				},
				Requires: "npx (Node.js)",
				Note:     "Seer is not available on self-hosted Sentry.",
			},
		},
	},
	{
		ID: "plausible", Name: "Plausible Analytics", Mark: "PA", Category: CategoryMonitoring,
		Summary:        "Visitors, pageviews, sources and goals, hosted or self-hosted.",
		About:          "A Stats API key lets agents query Plausible for visitors, pageviews, top pages, sources and goal conversions, on plausible.io or on your own instance.",
		ConnectionName: "plausible",
		DocsURL:        "https://plausible.io/docs/stats-api",
		Methods: []Method{
			{
				ID: "api", Label: "Stats API key", Recommended: true,
				Summary:     "Puts PLAUSIBLE_API_KEY in the agent's shell for the Stats API.",
				Kind:        KindAPI,
				URL:         "{url}/api/v2",
				Env:         []Entry{{Name: "PLAUSIBLE_API_KEY", Value: "{key}"}},
				Description: "Plausible Analytics Stats API at {url}/api/v2: POST /api/v2/query with Authorization: Bearer $PLAUSIBLE_API_KEY for visitors, pageviews, sources and goals.",
				Fields: []Field{
					{Key: "url", Label: "Plausible address", Type: FieldURL, Required: true, Default: "https://plausible.io", Placeholder: "https://plausible.io", Hint: "Your own address when you self-host."},
					secretField("key", "Stats API key", "", "Set as PLAUSIBLE_API_KEY in the agent's shell."),
				},
				Steps: []Step{
					{Text: "In Plausible, open Account settings → API keys.", URL: "{url}/settings/api-keys"},
					{Text: "Create a Stats API key and paste it below."},
				},
			},
		},
	},

	// ── Payments ────────────────────────────────────────────────────────
	{
		ID: "stripe", Name: "Stripe", Mark: "ST", Category: CategoryPayments,
		Summary:        "Customers, products, invoices, payment links and refunds.",
		About:          "Stripe's MCP server lets agents work with customers, products, prices, invoices, payment links and refunds, and search Stripe's docs. Start with a restricted test-mode key.",
		ConnectionName: "stripe",
		DocsURL:        "https://docs.stripe.com/mcp",
		Methods: []Method{
			{
				ID: "mcp", Label: "Stripe MCP server", Recommended: true,
				Summary: "Stripe's hosted MCP server, with a restricted key or signed in through the agent.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.stripe.com",
				Headers:     []Entry{{Name: "Authorization", Value: "Bearer {key}"}},
				Description: "Stripe through its MCP server: customers, products, prices, invoices, payment links, refunds and the Stripe docs.",
				Fields: []Field{
					{Key: "key", Label: "Restricted key", Type: FieldSecret, Placeholder: "rk_test_…", Hint: optionalToken},
				},
				Steps: []Step{
					{Text: "Open API keys in the Stripe Dashboard, in test mode first.", URL: "https://dashboard.stripe.com/test/apikeys"},
					{Text: "Create a restricted key for an agent, giving each resource agents need Read or Write and the rest None."},
					{Text: "Copy it and paste it below."},
				},
				SignIn: true,
				Note:   "Stripe's MCP server is phasing out full secret keys: use a restricted key made for agents.",
			},
			{
				ID: "cli", Label: "Restricted key for the Stripe CLI",
				Summary:     "Puts STRIPE_API_KEY in the agent's shell for the stripe CLI and the REST API.",
				Kind:        KindAPI,
				URL:         "https://api.stripe.com",
				Env:         []Entry{{Name: "STRIPE_API_KEY", Value: "{key}"}},
				Description: "Stripe for the stripe CLI and the REST API. STRIPE_API_KEY holds a restricted key, which the CLI picks up.",
				Fields: []Field{
					secretField("key", "Restricted key", "rk_test_…", "Set as STRIPE_API_KEY in the agent's shell."),
				},
				Steps: []Step{
					{Text: "Open API keys in the Stripe Dashboard, in test mode first.", URL: "https://dashboard.stripe.com/test/apikeys"},
					{Text: "Create a restricted key with only the resources agents need."},
					{Text: "Copy it and paste it below."},
				},
				Requires: "stripe",
			},
		},
	},
	{
		ID: "mollie", Name: "Mollie", Mark: "MO", Category: CategoryPayments,
		Summary:        "Payments, refunds, customers and subscriptions.",
		About:          "A Mollie API key lets agents call the Mollie API for payments, refunds, customers and subscriptions. Use the test key until you mean it.",
		ConnectionName: "mollie",
		DocsURL:        "https://docs.mollie.com/reference/authentication",
		Methods: []Method{
			{
				ID: "api", Label: "API key", Recommended: true,
				Summary:     "Puts MOLLIE_API_KEY in the agent's shell for the REST API.",
				Kind:        KindAPI,
				URL:         "https://api.mollie.com/v2",
				Env:         []Entry{{Name: "MOLLIE_API_KEY", Value: "{key}"}},
				Description: "The Mollie payments API. MOLLIE_API_KEY is set in the shell; send it as Authorization: Bearer $MOLLIE_API_KEY. Test keys start with test_, live keys with live_.",
				Fields: []Field{
					{Key: "key", Label: "API key", Type: FieldSecret, Required: true, Placeholder: "test_…", Pattern: `^(test|live)_`, Hint: "Set as MOLLIE_API_KEY in the agent's shell."},
				},
				Steps: []Step{
					{Text: "In the Mollie Dashboard, open Developers → API keys for the website profile.", URL: "https://my.mollie.com/dashboard"},
					{Text: "Copy the test API key (or the live one) and paste it below."},
				},
			},
		},
	},

	// ── Web & research ──────────────────────────────────────────────────
	{
		ID: "playwright", Name: "Playwright", Mark: "PW", Category: CategoryWeb,
		Summary:        "Drive a browser: open pages, click, type and take screenshots.",
		About:          "Microsoft's Playwright MCP server lets agents drive a browser through its accessibility tree: open pages, click, fill forms, read the page and take screenshots. It can start its own browser or attach to one already running.",
		ConnectionName: "playwright",
		DocsURL:        "https://playwright.dev/mcp/introduction",
		Methods: []Method{
			{
				ID: "mcp", Label: "Playwright MCP server", Recommended: true,
				Summary: "A local MCP server; no account needed.",
				Kind:    KindMCP, Transport: TransportStdio,
				Command: "npx",
				Args: []Arg{
					{Value: "-y"},
					{Value: "@playwright/mcp@latest"},
					{Value: "--headless", When: "headless"},
					{Value: "--cdp-endpoint={cdp}"},
				},
				Description: "Playwright browser automation: open pages, click, type, read the page's accessibility snapshot and take screenshots. Use it to check web UIs end to end.",
				Fields: []Field{
					{Key: "headless", Label: "Headless", Type: FieldToggle, Default: "true", Hint: "Run the browser without a window. Off: a window opens on this machine."},
					{Key: "cdp", Label: "Attach to a running browser", Type: FieldURL, Placeholder: "http://127.0.0.1:9222", Hint: "Optional. A Chromium browser's DevTools address; agents then use its tabs and sign-ins."},
				},
				Steps:    []Step{},
				Requires: "npx (Node.js) and Chrome, or a browser Playwright installed",
			},
		},
	},
	{
		ID: "brave-search", Name: "Brave Search", Mark: "BS", Category: CategoryWeb,
		Summary:        "Web, news, image and video search.",
		About:          "Brave's MCP server gives agents fresh web, news, image and video search results from Brave's own index, for research beyond what they already know.",
		ConnectionName: "brave-search",
		DocsURL:        "https://github.com/brave/brave-search-mcp-server",
		Methods: []Method{
			{
				ID: "mcp", Label: "Brave Search MCP server", Recommended: true,
				Summary: "Brave's local MCP server with a Search API key.",
				Kind:    KindMCP, Transport: TransportStdio,
				Command: "npx",
				Args:    []Arg{{Value: "-y"}, {Value: "@brave/brave-search-mcp-server"}},
				Env: []Entry{
					{Name: "BRAVE_API_KEY", Value: "{key}"},
					{Name: "BRAVE_MCP_TRANSPORT", Value: "stdio"},
				},
				Description: "Brave Search: web, news, image and video search with fresh results, for research beyond what you already know.",
				Fields: []Field{
					secretField("key", "Search API key", "", "Passed to the server as BRAVE_API_KEY."),
				},
				Steps: []Step{
					{Text: "Open the Brave Search API dashboard and subscribe to a plan (there is a free one).", URL: "https://api-dashboard.search.brave.com/app/keys"},
					{Text: "Create an API key and paste it below."},
				},
				Requires: "npx (Node.js)",
			},
		},
	},
	{
		ID: "context7", Name: "Context7", Mark: "C7", Category: CategoryWeb,
		Summary:        "Current documentation and code examples for libraries.",
		About:          "Context7 gives agents up-to-date, version-specific documentation and code examples for libraries and frameworks, so they stop relying on remembered APIs. It works without a key; a key raises the rate limits.",
		ConnectionName: "context7",
		DocsURL:        "https://context7.com/docs/resources/all-clients",
		Methods: []Method{
			{
				ID: "mcp", Label: "Context7 MCP server", Recommended: true,
				Summary: "Context7's hosted MCP server, with or without an API key.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "https://mcp.context7.com/mcp",
				Headers:     []Entry{{Name: "CONTEXT7_API_KEY", Value: "{key}"}},
				Description: "Context7: current, version-specific documentation and code examples for libraries and frameworks. Look a library up before relying on a remembered API.",
				Fields: []Field{
					{Key: "key", Label: "API key", Type: FieldSecret, Placeholder: "ctx7sk-…", Hint: "Optional. Raises rate limits and opens private repositories."},
				},
				Steps: []Step{
					{Text: "For a key, sign in to the Context7 dashboard and create one.", URL: "https://context7.com/dashboard"},
				},
			},
		},
	},

	// ── Communication ───────────────────────────────────────────────────
	{
		ID: "slack", Name: "Slack", Mark: "SL", Category: CategoryComms,
		Summary:        "Post messages and read channels as a Slack app.",
		About:          "A bot token of your own Slack app lets agents call the Slack Web API: post to channels, read history and reply in threads, limited to the scopes and channels you give the app.",
		ConnectionName: "slack",
		DocsURL:        "https://docs.slack.dev/authentication/tokens",
		Methods: []Method{
			{
				ID: "api", Label: "Bot token", Recommended: true,
				Summary:     "Puts SLACK_BOT_TOKEN in the agent's shell for the Web API.",
				Kind:        KindAPI,
				URL:         "https://slack.com/api",
				Env:         []Entry{{Name: "SLACK_BOT_TOKEN", Value: "{token}"}},
				Description: "The Slack Web API as the agents' Slack app. SLACK_BOT_TOKEN is set in the shell; send it as Authorization: Bearer $SLACK_BOT_TOKEN, for example to chat.postMessage or conversations.history.",
				Fields: []Field{
					{Key: "token", Label: "Bot User OAuth Token", Type: FieldSecret, Required: true, Placeholder: "xoxb-…", Pattern: `^xox[bp]-`, Hint: "Set as SLACK_BOT_TOKEN in the agent's shell."},
				},
				Steps: []Step{
					{Text: "Create a Slack app for your workspace.", URL: "https://api.slack.com/apps"},
					{Text: "Under OAuth & Permissions add the bot scopes agents need, such as chat:write and channels:history, and install the app."},
					{Text: "Copy the Bot User OAuth Token and paste it below."},
					{Text: "Invite the app to each channel it should read or post in."},
				},
			},
		},
	},

	// ── Home & self-hosted ──────────────────────────────────────────────
	{
		ID: "home-assistant", Name: "Home Assistant", Mark: "HA", Category: CategoryHome,
		Summary:        "Read states and control the devices exposed to Assist.",
		About:          "Home Assistant's Model Context Protocol Server integration lets agents read the state of your home and control the entities you expose to Assist. The token acts as the user who made it.",
		ConnectionName: "home-assistant",
		DocsURL:        "https://www.home-assistant.io/integrations/mcp_server/",
		Methods: []Method{
			{
				ID: "mcp", Label: "Home Assistant MCP server", Recommended: true,
				Summary: "The built-in MCP Server integration with a long-lived access token.",
				Kind:    KindMCP, Transport: TransportHTTP,
				URL:         "{url}/api/mcp",
				Headers:     []Entry{{Name: "Authorization", Value: "Bearer {token}"}},
				Description: "Home Assistant at {url} through its MCP Server integration: read states and control the entities exposed to Assist.",
				Fields: []Field{
					{Key: "url", Label: "Home Assistant address", Type: FieldURL, Required: true, Default: "http://homeassistant.local:8123", Placeholder: "http://homeassistant.local:8123", Hint: "The address this machine reaches Home Assistant on."},
					secretField("token", "Long-lived access token", "", "Sent as the Authorization header."),
				},
				Steps: []Step{
					{Text: "In Home Assistant, add the Model Context Protocol Server integration (Settings → Devices & services → Add integration).", URL: "{url}/config/integrations/dashboard"},
					{Text: "Choose which entities Assist exposes: those are the ones agents can control.", URL: "{url}/config/voice-assistants/expose"},
					{Text: "Open your profile's Security tab and create a long-lived access token.", URL: "{url}/profile/security"},
					{Text: "Paste the token below."},
				},
				Note: "Agents can control every exposed entity, with the rights of the token's user.",
			},
		},
	},
}
