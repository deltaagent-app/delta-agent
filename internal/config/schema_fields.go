package config

// configSections is the configuration's single source of truth: every TOML
// table and key, in the order the default file writes them, with its
// documentation, accepted values, effective mode and default-file comments.
func configSections() []SectionDef {
	allModules := "All: {{all_modules}}."
	return []SectionDef{
		{
			Path:        "server",
			Description: "The HTTP listener, sign-in, allowed origins and hosts, remote access and TLS certificates.",
			Fields: []FieldDef{
				field("addr", `"127.0.0.1:8789"`, "host:port listen address", ApplyRestart,
					"The address the HTTP API and web UI listen on.").restart(1),
				field("db", `""`, "path; empty uses <data dir>/delta-agent.db", ApplyRestart,
					"The SQLite database path.").omitted(),
				field("auth", `"on"`, `"on" or "off"`, ApplyRestart,
					`Whether every API call needs a sign-in. "off" lets any local program, agents included, act as the operator; it is refused beyond loopback and with a public_url.`).
					withNotes(
						"# Every API call needs a sign-in. The first start makes an operator token and",
						"# prints a link that signs your browser in; only the token's SHA-256 is kept",
						"# here, so agents cannot read it. `delta-agent token url` prints another link.",
						"# \"off\" lets any program on this machine, agents included, act as you.",
					).restart(2),
				field("token_sha256", `""`, "64 hex characters (SHA-256 of the operator token)", ApplyRestart,
					"The SHA-256 of the operator token, written by the first start and `delta-agent token new`. Cannot be combined with token.").
					secret().commented().withTrailing("   # set by the first start and by `delta-agent token new`"),
				field("token", `""`, "operator token string", ApplyRestart,
					"The operator token in plain text instead of token_sha256. Agents can read it in config.toml.").
					secret().commented().withTrailing("          # the token itself instead; agents can read it here").restart(3),
				field("allowed_origins", `[]`, "list of http(s) origins", ApplyRestart,
					"Extra origins allowed for mutating requests (reverse proxy or separate UI origin).").
					withTrailing("   # extra origins allowed for mutating requests").restart(5),
				field("allowed_hosts", `[]`, "list of host names", ApplyRestart,
					"Extra Host names allowed to call the API, such as a tailnet name.").
					withTrailing("     # extra Host names allowed to call the API (e.g. tailnet name)").restart(4),
				field("public_url", `""`, "absolute http(s) origin", ApplyRestart,
					"The address other devices browse to, such as https://platform.example.com. Its host and origin are allowed, notification links use it, and the server refuses to start without a token while it is set.").
					withNotes(
						"# Remote access (docs/guides/remote.md). public_url is the address you browse to",
						"# from other devices, such as \"https://platform.example.com\": its host and origin",
						"# are allowed, notification links use it, and the server refuses to start",
						"# without a token while it is set.",
					).restart(6),
				field("tls", `""`, `"" (off), "acme" or "files"`, ApplyRestart,
					`How Delta Agent serves HTTPS itself: "" behind a proxy or tunnel, "acme" for Let's Encrypt on public_url's host, or "files" for tls_cert and tls_key.`).
					values("", "acme", "files").withNotes(
					"# HTTPS served by Delta Agent itself: \"\" (none; plain HTTP behind a reverse proxy",
					"# or tunnel), \"acme\" (Let's Encrypt for public_url's host) or",
					"# \"files\" (tls_cert and tls_key). HTTPS listens on https_addr; addr stays the",
					"# plain listener that agents and local scripts use.",
				).restart(7),
				field("https_addr", `":443"`, "host:port listen address", ApplyRestart,
					"The HTTPS listener used while tls is set.").commented(),
				field("http_addr", `":80"`, "host:port listen address", ApplyRestart,
					"A plain HTTP listener that answers ACME HTTP-01 challenges and redirects other requests to public_url.").
					commented().withTrailing("    # ACME HTTP-01 challenges and a redirect to public_url"),
				field("acme_email", `""`, "email address", ApplyRestart,
					"Contact address for certificate expiry notices.").
					commented().withTrailing("      # contact for certificate expiry notices"),
				field("acme_ca", `""`, "https:// ACME directory URL", ApplyRestart,
					"The ACME directory URL; empty uses Let's Encrypt production.").
					commented().withTrailing("         # default Let's Encrypt production"),
				field("tls_cert", `""`, "path to a PEM certificate", ApplyRestart,
					"The PEM certificate file for tls = \"files\"; read again when it changes.").commented(),
				field("tls_key", `""`, "path to a PEM private key", ApplyRestart,
					"The PEM private key file for tls = \"files\"; read again when it changes.").commented(),
				field("acme_dir", `""`, "path; empty uses <data dir>/acme", ApplyRestart,
					"Directory caching the ACME account key and certificates.").omitted(),
			},
		},
		{
			Path:        "logs",
			Description: "Server log format.",
			Fields: []FieldDef{
				field("format", `"text"`, `"text" or "json"`, ApplyRestart,
					"The slog handler format; --log-format overrides it for one run.").
					values("text", "json").withTrailing("        # text|json"),
			},
		},
		{
			Path:        "runtime",
			Description: "Where agents' terminals run: Delta Agent's built-in terminal host or a herdr session.",
			Fields: []FieldDef{
				field("backend", `"direct"`, `"direct" or "herdr"`, ApplyLiveIdle,
					`Where agents run: "direct" is Delta Agent's built-in terminal host (Linux and macOS); "herdr" uses panes of a herdr session. New files get direct on Linux and macOS and herdr elsewhere; a file without the key means herdr. Settings can switch this live while no task is active or starting.`).
					values("direct", "herdr").withNotes(
					"# Where agents run: \"direct\" (Delta Agent's own terminal host, `delta-agent host`,",
					"# included on Linux and macOS) or \"herdr\" (panes of a herdr",
					"# session, below; herdr is a separate terminal multiplexer, https://herdr.dev).",
					"# Either way agents keep running when the Delta Agent server restarts.",
					"# Settings can switch this live while no task is active or starting.",
				),
				field("host_socket", `""`, "path; empty uses <data dir>/host.sock", ApplyRestart,
					"The direct backend's Unix socket.").
					commented().withTrailing("     # direct only; default <data dir>/host.sock").restart(8),
				field("host_rows", `40`, "10-500; 0 uses 40", ApplyRestart,
					"The row count new terminal-host panes start with.").commented(),
				field("host_cols", `120`, "40-1000; 0 uses 120", ApplyRestart,
					"The column count new terminal-host panes start with.").commented(),
			},
		},
		{
			Path:          "herdr",
			Description:   "The herdr terminal multiplexer integration, used when runtime.backend is \"herdr\".",
			HeaderComment: "                 # used when backend = \"herdr\"",
			Fields: []FieldDef{
				field("session", `"delta-agent"`, "herdr session name", ApplyRestart,
					"The herdr session that holds task panes.").restart(9),
				field("binary", `"herdr"`, "executable name or path", ApplyRestart,
					"The herdr executable to run."),
				field("auto_start", `true`, "true or false", ApplyRestart,
					"Start herdr automatically when it is not running."),
				field("protocol", `22`, "integer protocol version", ApplyRestart,
					"The oldest herdr protocol accepted (herdr 0.9 or later).").
					withTrailing("           # the oldest accepted: herdr 0.9 or later"),
				field("remote", `""`, "herdr --remote target", ApplyRestart,
					"Experimental herdr --remote target passed to the headless server.").
					withTrailing("            # experimental: herdr --remote <target>"),
			},
		},
		{
			Path:        "agents",
			Description: "The default agent platform, platforms tasks may use, optional features and custom agent kinds.",
			Fields: []FieldDef{
				field("default", `"claude"`, "agent platform or custom kind", ApplyRestart,
					"The agent platform a task uses when it names none."),
				field("allowed", `[]`, "list of agent platforms: claude, codex, opencode, agy", ApplyLive,
					"The agent platforms tasks may use. None is used until it is listed here or added under Settings › Subscriptions. Custom agents are always allowed.").
					withNotes(
						"# The agent platforms tasks may use: claude, codex, opencode, agy. None is used",
						"# until it is listed here or added under Settings > Subscriptions, and",
						"# only listed platforms show their plan usage in the top bar.",
					),
				field("other_models", `[]`, "list of agent platforms: claude, codex", ApplyLive,
					"The agent platforms whose model menu also offers another subscription's models: OpenCode Go's, on the API key Delta Agent holds. Same as Settings › Subscriptions › Advanced › Other models.").
					withNotes(
						"# Offer another subscription's models (OpenCode Go) in Claude Code or Codex too:",
						"# claude, codex. It needs the plan's API key, stored under Settings >",
						"# Subscriptions > Advanced.",
					),
				field("learnings", `true`, "true or false", ApplyRestart,
					"Ask runs with settings kept from a named agent to propose memories and skills at the end; proposals wait in the Library for a human.").
					withNotes(
						"# Ask runs with settings kept from a named agent to propose memories and skills at the end.",
						"# Proposals wait in the Library for a human to accept or dismiss.",
					).value(func(c Config) any { return c.Agents.LearningsEnabled() }),
				field("subtasks", `true`, "true or false", ApplyRestart,
					"Let an agent start subtasks; they start through the queue and end in review.").
					withNotes(
						"# Let an agent start subtasks.",
						"# Subtasks start through the queue and end in review like any task.",
					).value(func(c Config) any { return c.Agents.SubtasksEnabled() }),
				field("platform_core", `false`, "true or false", ApplyRestart,
					"Give new tasks Delta Agent's replies guide and reply-block protocols as part of the system prompt or instructions (Claude, Codex, OpenCode) or at the head of the brief (custom agents, Antigravity CLI).").
					withNotes(
						"# Give new tasks Delta Agent's replies guide and reply-block protocols as",
						"# part of the agent's system prompt or instructions (Claude, Codex,",
						"# OpenCode) or at the head of the brief (custom agents, Antigravity CLI),",
						"# where compaction cannot summarise them away.",
					),
				field("autocompact_tokens", `280000`, "100000-300000; 0 uses 280000", ApplyRestart,
					"The compaction window of every Claude, Codex and OpenCode task that names none.").
					withNotes(
						"# Compaction window of every Claude, Codex and OpenCode task that names",
						"# none: the agent compacts before its context reaches it (100000-300000).",
					).value(func(c Config) any { return int(c.Agents.CompactionWindow()) }),
				field("codex_app_server", `false`, "true or false", ApplyRestart,
					"Pilot: drive Codex tasks over the structured messages of `codex app-server` instead of its terminal app. The task's pane then shows no Codex screen. Runs on a remote runner of an older version keep the terminal app.").
					withNotes(
						"# Pilot: drive Codex tasks over the structured messages of",
						"# `codex app-server` instead of its terminal app. The task's pane then",
						"# shows no Codex screen. Runs on a remote runner of an older version",
						"# keep the terminal app.",
					),
				field("claude_stream_json", `false`, "true or false", ApplyRestart,
					"Pilot: drive Claude Code tasks over structured messages (`claude --print` with stream-json) instead of its terminal app. The task's pane then shows no Claude screen. A folder Claude Code would first ask about (trust, or MCP servers of the repository) and a remote runner of an older version keep the terminal app.").
					withNotes(
						"# Pilot: drive Claude Code tasks over structured messages",
						"# (`claude --print` with stream-json) instead of its terminal app. The",
						"# task's pane then shows no Claude screen. A folder Claude Code would",
						"# first ask about (trust, or MCP servers of the repository) and a remote",
						"# runner of an older version keep the terminal app.",
					),
			},
		},
		{
			Path:         "agents.custom",
			Description:  "Additional agent kinds declared as [[agents.custom]] tables. Each must have a kind, binary and args; optional fields make it a pluggable adapter with session resume, structured transcripts, status detection and approval dialogs.",
			DefaultStyle: "example",
			Example: []string{
				"# Additional agent kinds herdr understands. The configured binary is",
				"# validated on task creation and may differ from kind; transcripts are",
				"# always the terminal fallback.",
				"# [[agents.custom]]",
				"# kind = \"aider\"",
				"# label = \"Aider\"",
				"# binary = \"aider\"",
				"# args = []",
				"# transcripts = \"terminal\"",
				"# capabilities = []",
			},
			Fields: []FieldDef{
				field("kind", `""`, "lower-case slug [a-z][a-z0-9_-]{0,31}", ApplyRestart,
					"Required. The custom agent kind; may not shadow a built-in agent and must be unique."),
				field("label", `""`, "display name; empty uses kind", ApplyRestart,
					"The label shown for the agent."),
				field("binary", `""`, "executable name or path", ApplyRestart,
					"Required. The executable to start; validated on task creation."),
				field("args", `[]`, "list of strings", ApplyRestart,
					"Arguments passed on every fresh launch."),
				field("transcripts", `"terminal"`, `"terminal" or "native"`, ApplyRestart,
					"How Delta Agent reads the agent's conversation; custom kinds without a native parser use terminal. With protocol = \"acp\" it is always native.").
					values("terminal", "native").withNotes(
					"# Additional agent kinds herdr understands. The configured binary is",
					"# validated on task creation and may differ from kind; transcripts are",
					"# always the terminal fallback.",
				).withAfter("# [[agents.custom]]", `# kind = "aider"`, `# label = "Aider"`, `# binary = "aider"`, `# args = []`, `# transcripts = "terminal"`, `# capabilities = []`),
				field("capabilities", `[]`, "list of strings", ApplyRestart,
					"Display metadata for the agent's capabilities."),
				field("protocol", `"terminal"`, `"terminal" or "acp"`, ApplyRestart,
					"How Delta Agent talks with the agent: through its terminal app, or over the Agent Client Protocol on its stdin and stdout. An ACP agent takes no resume_args, session_id_flag, transcript, status or dialog settings.").values("terminal", "acp"),
				field("preset", `""`, "a built-in adapter preset name", ApplyRestart,
					"Merge a built-in adapter preset into this entry."),
				field("adapter_file", `""`, "path to a JSON or TOML adapter file", ApplyRestart,
					"Merge an adapter descriptor file into this entry."),
				field("resume_args", `[]`, "list of strings", ApplyRestart,
					"Static arguments before the session id on resume."),
				field("session_id_flag", `""`, "flag string", ApplyRestart,
					"Flag that passes a Delta Agent chosen session id on fresh starts."),
				field("session_id_flags", `[]`, "list of strings", ApplyRestart,
					"Flags or subcommand prefixes whose following token carries the session id."),
				field("model_flag", `""`, "flag string", ApplyRestart,
					"Flag that passes the selected model id. An ACP agent without one is told the model once its session is open."),
				field("effort_flag", `""`, "flag string", ApplyRestart,
					"Flag that passes the selected reasoning effort."),
				field("efforts", `[]`, "list of strings", ApplyRestart,
					"Valid effort values for effort_flag."),
			},
		},
		{
			Path:         "agents.custom.transcript",
			Description:  "Where a custom agent's native transcript lives and how its records map to messages and usage.",
			DefaultStyle: "omit",
			Fields: []FieldDef{
				field("format", `""`, `"jsonl" or empty`, ApplyRestart,
					"The native transcript format.").values("", "jsonl"),
				field("path_template", `""`, "path template with {{home}}, {{config_dir}}, {{repo_path}}, {{repo_slug}}, {{repo_hash}}, {{session_id}}", ApplyRestart,
					"Locates a session log file; a leading ~ expands to the agent user's home."),
				field("session_glob", `""`, "filepath.Glob pattern with the same placeholders", ApplyRestart,
					"Pattern scanned by prompt-based session discovery."),
				field("role_field", `""`, "dot path", ApplyRestart, "Transcript field holding the message role."),
				field("content_field", `""`, "dot path", ApplyRestart, "Transcript field holding the message content."),
				field("kind_field", `""`, "dot path", ApplyRestart, "Transcript field holding the record kind."),
				field("timestamp_field", `""`, "dot path", ApplyRestart, "Transcript field holding the timestamp."),
				field("id_field", `""`, "dot path", ApplyRestart, "Transcript field holding the record id."),
				field("session_id_field", `""`, "dot path", ApplyRestart, "Transcript field holding the session id."),
				field("tool_name_field", `""`, "dot path", ApplyRestart, "Transcript field holding a tool call's name."),
				field("tool_input_field", `""`, "dot path", ApplyRestart, "Transcript field holding a tool call's input."),
				field("tool_output_field", `""`, "dot path", ApplyRestart, "Transcript field holding a tool result."),
				field("model_field", `""`, "dot path", ApplyRestart, "Transcript field holding the model name."),
				field("role_map", `{}`, "map of record role to user, assistant or system", ApplyRestart,
					"Normalizes agent-specific role strings."),
				field("kind_map", `{}`, "map of record kind to text, thinking, tool_call, tool_result or status", ApplyRestart,
					"Normalizes agent-specific kind strings."),
			},
		},
		{
			Path:         "agents.custom.transcript.usage",
			Description:  "Maps JSON dot-paths in a transcript record to usage figures.",
			DefaultStyle: "omit",
			Fields: []FieldDef{
				field("input_tokens", `""`, "dot path", ApplyRestart, "Path to input token usage."),
				field("output_tokens", `""`, "dot path", ApplyRestart, "Path to output token usage."),
				field("cache_read_tokens", `""`, "dot path", ApplyRestart, "Path to cache read token usage."),
				field("cache_write_tokens", `""`, "dot path", ApplyRestart, "Path to cache write token usage."),
				field("cost_usd", `""`, "dot path", ApplyRestart, "Path to reported cost in USD."),
				field("context_used", `""`, "dot path", ApplyRestart, "Path to the context tokens used."),
				field("context_limit", `""`, "dot path", ApplyRestart, "Path to the model's context limit."),
			},
		},
		{
			Path:         "agents.custom.status",
			Description:  "Regex-based status detection rules for the built-in terminal host.",
			DefaultStyle: "omit",
			Fields: []FieldDef{
				field("working", `[]`, "list of regular expressions", ApplyRestart, "Patterns that mark the agent as working."),
				field("blocked", `[]`, "list of regular expressions", ApplyRestart, "Patterns that mark the agent as waiting for input."),
				field("idle", `[]`, "list of regular expressions", ApplyRestart, "Patterns that mark the agent as idle."),
				field("skip", `[]`, "list of regular expressions", ApplyRestart, "Patterns whose screen is ignored for status detection."),
				field("title_working", `""`, "regular expression", ApplyRestart, "Pattern for a terminal title showing the agent is working."),
				field("title_idle", `""`, "regular expression", ApplyRestart, "Pattern for a terminal title showing the agent is idle."),
			},
		},
		{
			Path:         "agents.custom.dialog",
			Description:  "How a custom agent's approval dialog options are recognized.",
			DefaultStyle: "omit",
			Fields: []FieldDef{
				field("layout", `""`, `"list" or "buttons"`, ApplyRestart,
					"The dialog option layout.").values("list", "buttons"),
				field("allow_labels", `[]`, "list of exact labels", ApplyRestart,
					"Exact labels for the agent's allow-once option."),
				field("command_prefix", `""`, "string prefix", ApplyRestart,
					"Marks a single-line command in the dialog context."),
				field("edit_prefix", `""`, "string prefix", ApplyRestart,
					"Marks a file path being edited in the dialog context."),
				field("mcp_prefix", `""`, "string prefix", ApplyRestart,
					"Marks an MCP tool call line in the dialog context."),
			},
		},
		{
			Path:        "modules",
			Description: "Optional feature modules that are switched on globally.",
			Fields: []FieldDef{
				field("enabled", `[]`, "list of module keys", ApplyLive,
					"The modules that are on. Removing the line or section turns every module on; a new install lists them all. Settings › Modules switches them live, also per project.").
					withNotes(
						"# Optional parts of Delta Agent. One that is not listed disappears from the rail",
						"# and the dialogs, its instructions are not sent to agents and it starts no",
						"# work; nothing is deleted. Settings > Modules switches them live, also per",
						"# project. "+allModules,
						"# Remove the line (or the section) to turn every module on.",
					).value(func(c Config) any { return c.Modules.Keys() }),
			},
		},
		{
			Path:        "ui",
			Description: "Web UI behaviour.",
			Fields: []FieldDef{
				field("concurrency_warning", `2`, "integer", ApplyRestart,
					"Advisory warning when this many same-repository tasks are live."),
				field("notifications", `true`, "true or false", ApplyLive,
					"Show native desktop notifications through herdr when a task needs input or fails."),
			},
		},
		{
			Path:        "queue",
			Description: "Hard limits on how many agent runs may be live at once.",
			Fields: []FieldDef{
				field("max_concurrent", `4`, "integer >= 1", ApplyLive,
					"Hard global limit on active tasks (review and waiting hold no slot); manual starts return 409 when full.").
					withNotes("# Hard limits for live agent runs. Manual starts return 409 when full."),
				field("max_per_repo", `2`, "integer >= 1", ApplyLive,
					"Hard per-repository limit on active tasks."),
				field("hold_above_memory_pressure", `0`, "0-100 (percent; 0 = never hold)", ApplyRestart,
					"Hold queued starts on a machine while some process there waits for memory more than this percentage of the time. A manual start is never held.").
					withNotes(
						"# Hold queued starts on a machine (this server or each runner, by its own",
						"# /proc/pressure/memory some avg10) while some process there waits for memory",
						"# more than this share of the time (in percent). 0 never holds; a manual",
						"# start is never held.",
					).restart(18),
			},
		},
		{
			Path:        "task_scope",
			Description: "Per-task systemd scopes that bound the memory and OOM priority of each task agent and everything it starts.",
			Fields: []FieldDef{
				field("enabled", `true`, "true or false", ApplyRestart,
					"Run each task in its own transient systemd scope. A host without a systemd user manager skips the scope instead of failing the run.").
					withNotes(
						"# Run each task agent, and everything it starts, in its own transient systemd",
						"# scope so a build burst is throttled and killed inside the task and not in the",
						"# session that holds the desktop. Without a systemd user manager: a cgroup of",
						"# Delta Agent's own where it may make one (its container image), else only the",
						"# OOM ranks. memory_high throttles, memory_max is the hard line; set them",
						"# equal for a kill at the limit without the throttle.",
					).value(func(c Config) any { return c.TaskScope.TaskScopeEnabled() }).restart(11),
				field("memory_high", `"4G"`, "systemd size (e.g. 4G)", ApplyRestart,
					"The task scope's memory.high: throttles and reclaims.").restart(12),
				field("memory_max", `"6G"`, "systemd size (e.g. 6G)", ApplyRestart,
					"The task scope's memory.max: breaches kill processes inside the scope.").restart(13),
				field("memory_swap_max", `"1G"`, "systemd size (e.g. 1G)", ApplyRestart,
					"Limits swap used by the task scope.").restart(14),
				field("oom_score_adjust", `500`, "-1000 to 1000", ApplyRestart,
					"Raises the task's descendants for the kernel OOM killer above Chromium's renderers.").restart(15),
				field("slice", `"deltaagent-tasks.slice"`, "systemd slice unit name (.slice)", ApplyRestart,
					"The parent slice holding every task scope.").restart(16),
				field("slice_memory_high", `""`, `systemd size ("16G") or share ("50%"); empty leaves the slice unlimited`, ApplyRestart,
					"The memory.high of the parent slice, so all task agents together are throttled before the desktop is.").
					withNotes(
						"# memory_high of the slice itself, for all task agents together, so they are",
						"# throttled before the desktop is: a size (\"16G\") or a share of memory",
						"# (\"50%\"). Empty leaves the slice without a limit.",
					).restart(17),
			},
		},
		{
			Path:        "agent_user",
			Description: "Runs task agents as a separate OS user instead of the server's user.",
			Fields: []FieldDef{
				field("name", `""`, "portable user name (not root or the server's own user)", ApplyRestart,
					"The separate account agents run as; empty runs agents as the server's user.").
					withNotes(
						"# Run task agents as this separate OS user (not in docker or sudo, no WSL",
						"# interop) instead of the server's own. Set it up first with",
						"# `delta-agent agent-user setup`; `delta-agent doctor` checks the result. Empty runs",
						"# agents as the server's user.",
					).restart(19),
				field("home_view", `""`, "absolute path; empty uses <data dir>/agent-home", ApplyRestart,
					"A directory where the server can read the agent user's home (for example a bindfs mount).").
					withTrailing("   # default: <data dir>/agent-home").restart(20),
			},
		},
		{
			Path:        "container",
			Description: "Runs each task agent in a Docker or Podman container that sees only the task's workspace, repository git directory and a home of its own.",
			Fields: []FieldDef{
				field("enabled", `false`, "true or false", ApplyRestart,
					"Run task agents in containers instead of on the host.").
					withNotes(
						"# Run each task agent in a Docker or Podman container that sees only its",
						"# workspace, the repository's git folder and a home of its own (Linux and",
						"# macOS). Sign the agents in once with `delta-agent container login claude`;",
						"# `delta-agent doctor` checks the setup. Limits come from [task_scope].",
					),
				field("runtime", `""`, `"docker", "podman" or empty`, ApplyRestart,
					"The container engine; empty uses podman when installed, else docker.").
					values("", "docker", "podman").withTrailing("        # docker or podman; empty: podman, else docker"),
				field("image", `""`, "container image reference", ApplyRestart,
					"The image agents run in; empty uses Delta Agent's built-in image. A project's devcontainer or chosen image wins.").
					withTrailing("          # the default image; empty: Delta Agent's built-in one. A project's devcontainer or chosen image wins"),
				field("network", `"full"`, `"full", "allowlist" or "host"`, ApplyRestart,
					`The container network: full reaches the internet but not this machine's services on Linux; allowlist reaches only the model API and the hosts in allow; host shares the host network.`).
					values("full", "allowlist", "host").
					withTrailing("    # full: internet, not this machine's services (Linux); allowlist: only the model API and allow; host: share the host network").
					value(func(c Config) any {
						if c.Container.Network == "" {
							return ContainerNetworkFull
						}
						return c.Container.Network
					}),
				field("allow", `[]`, "list of hosts or *.domain rules", ApplyRestart,
					"Hosts an agent on the allowlist network may reach besides its model API.").
					withTrailing("        # allowlist hosts besides the model API, e.g. \"github.com\", \"*.npmjs.org\""),
				field("cpus", `""`, `positive decimal number as text (e.g. "2")`, ApplyRestart,
					"Caps the CPUs a container may use; empty sets no cap.").
					withTrailing("           # e.g. \"2\"; empty: no CPU cap"),
				field("max_cpus", `""`, `positive decimal number as text (e.g. "4"); empty uses cpus`, ApplyRestart,
					"The most CPUs a project or a task can ask for in the sandbox; empty takes the value of cpus.").
					withTrailing("       # the most a project or task in the sandbox can set; empty: cpus"),
				field("max_memory", `""`, `systemd size such as "16G"; empty uses [task_scope] memory_max`, ApplyRestart,
					"The most memory a project or a task can ask for in the sandbox; empty takes [task_scope] memory_max.").
					withTrailing("     # the same for memory; empty: [task_scope] memory_max"),
				field("model_addresses", `[]`, `list of "<agent>=<address>"`, ApplyRestart,
					"Addresses of models an agent was pointed at instead of its maker's. In the sandbox that agent reaches them in every permission mode, also on a private network.").
					withTrailing("# e.g. \"claude=http://192.0.2.20:11434\"; the sandbox lets that agent reach it in every mode"),
				field("home", `""`, "absolute directory path; empty uses <data dir>/container-home", ApplyRestart,
					"The host directory that is the agent's home in every container.").
					withTrailing("           # default: <data dir>/container-home"),
			},
		},
		{
			Path:        "sandbox",
			Description: "The sandbox of a project (chosen when it is created, or later in its settings), where this server has no containers and bubblewrap carries it out.",
			Fields: []FieldDef{
				field("tool_folders", `[]`, "list of absolute folders; not the home folder itself", ApplyRestart,
					"Folders with tools that every sandbox started with bubblewrap also sees, read-only. Their bin folder goes on PATH.").
					withNotes(
						"# A project in the sandbox runs its tasks with bubblewrap when",
						"# [container] is off (Linux). They see the system's programs and the agent's",
						"# CLI. List further folders with tools here, read-only, e.g. \"~/.cargo\" or",
						"# \"/opt/node\"; everything in them is readable for the agents.",
					),
			},
		},
		{
			Path:        "connections",
			Description: "Customizes the built-in connection catalogue.",
			Fields: []FieldDef{
				field("catalog_file", `""`, "path to a JSON catalogue file", ApplyRestart,
					"A JSON file of additional catalogue entries shown beside the built-in services. It is read once at start-up; a missing or invalid file fails the start.").
					withNotes(
						"# A JSON file of additional connection catalogue entries, shown beside the",
						"# built-in services in Add connection (README, Custom catalogue entries).",
						"# Empty shows only the built-in catalogue.",
					),
			},
		},
		{
			Path:        "git",
			Description: "Per-task git worktree isolation and repository clone location.",
			Fields: []FieldDef{
				field("worktrees", `true`, "true or false", ApplyLive,
					"Run each new task in a git checkout in its own worktree and record the branch; false keeps tasks in the project folder.").
					withNotes(
						"# Run each new task in a git checkout in its own worktree and record the",
						"# branch. false keeps every task in the project folder itself.",
					),
				field("worktree_root", `""`, "path; empty uses <data dir>/worktrees", ApplyRestart,
					"Where task worktrees are created.").
					withTrailing("   # default: <data dir>/worktrees"),
				field("projects_root", `""`, "path; empty uses the server user's home folder", ApplyRestart,
					"Where New project › Clone a repository puts clones unless another folder is chosen.").
					withTrailing("   # where Clone a repository puts new projects; default: your home folder"),
			},
		},
		{
			Path:        "storage",
			Description: "Data directory, retention, tool-output trimming and backups.",
			Fields: []FieldDef{
				field("data_dir", `""`, "path; empty uses $XDG_DATA_HOME/delta-agent", ApplyRestart,
					"This instance's state directory. The database, worktrees and backups default under it.").
					withNotes("# This instance's state. The database, worktrees and backups default to it.").
					withTrailing("          # default: $XDG_DATA_HOME/delta-agent").restart(10),
				field("retention_days", `0`, "integer >= 0; 0 disables retention", ApplyLive,
					"Delete terminal tasks older than this many days.").
					withNotes("# Delete terminal tasks older than this many days; 0 disables retention."),
				field("trim_tool_output_days", `0`, "integer >= 0; 0 keeps all output", ApplyLive,
					"Cut the tool output of tasks finished more than this many days ago to its first and last kilobyte.").
					withNotes(
						"# Cut the tool output (command output, files read) of tasks finished more",
						"# than this many days ago to its first and last kilobyte; the tasks and the",
						"# rest of their conversation stay. 0 keeps all output.",
					),
				field("backup_dir", `""`, "path; empty uses <data dir>/backups", ApplyRestart,
					"Where backups are kept.").
					withTrailing("        # default: <data dir>/backups"),
				field("backup_time", `"03:00"`, "local 24-hour HH:MM time; empty disables scheduled backups", ApplyRestart,
					"The local time of the daily backup.").
					withNotes("# Local HH:MM time of the daily backup; empty disables scheduled backups."),
				field("daily_backups", `7`, "integer >= 0; 0 takes none", ApplyRestart,
					"Scheduled daily copies kept in backup_dir.").
					withNotes("# Scheduled copies kept in backup_dir: daily and weekly. 0 takes none."),
				field("weekly_backups", `4`, "integer >= 0; 0 takes none", ApplyRestart,
					"Scheduled weekly copies kept in backup_dir."),
				field("migration_backups", `1`, "integer >= 0; 0 migrates without one", ApplyRestart,
					"Copies of the database taken before an upgrade migrates it.").
					withNotes(
						"# Copies of the database taken before an upgrade migrates it, kept in",
						"# backup_dir for `delta-agent restore`; 0 migrates without one.",
					).value(func(c Config) any { return c.Storage.KeepMigrationBackups() }),
				field("manual_backups", `5`, "integer >= 0; 0 keeps all", ApplyRestart,
					"Manual backups (Back up now, `delta-agent backup`) kept in backup_dir.").
					withNotes(
						"# Manual backups (Back up now, `delta-agent backup`) kept in backup_dir;",
						"# older ones are pruned after a new one; 0 keeps all.",
					).value(func(c Config) any { return c.Storage.KeepManualBackups() }),
			},
		},
		{
			Path:        "notifications",
			Description: "Outbound task notifications: legacy single destination, named destinations, link base, schedule alert and quiet hours.",
			Fields: []FieldDef{
				field("webhook_url", `""`, "http(s) URL or smtp(s) URL", ApplyLive,
					`Legacy single destination named "default". Deprecated in favor of [[notifications.webhooks]].`).
					deprecated(`use [[notifications.webhooks]] (a destination named "default" replaces it)`).secret().
					withNotes(
						"# Send task transitions to Slack, Discord, Microsoft Teams, ntfy, email or a",
						"# generic JSON endpoint. Failed deliveries are retried (network errors, 5xx,",
						"# 429) and logged. webhook_url is the destination named \"default\".",
					).withTrailing("        # empty: no default destination"),
				field("webhook_events", `["needs_input", "review", "done", "failed", "schedule_blocked", "pause", "spend_alert", "bake_off_ready", "agent_schedule", "agent_waiting"]`, "list of events: needs_input, review, done, failed, schedule_blocked, pause, spend_alert, bake_off_ready, agent_schedule, agent_waiting", ApplyLive,
					"Legacy destination's events. Deprecated in favor of [[notifications.webhooks]].").
					deprecated(`use [[notifications.webhooks]]; events on a named destination replace it`),
				field("webhook_format", `"slack"`, `"slack", "generic", "discord", "teams", "ntfy" or "email"`, ApplyLive,
					"Legacy destination's payload format. Deprecated in favor of [[notifications.webhooks]].").
					deprecated(`use [[notifications.webhooks]]; format on a named destination replaces it`).
					values("slack", "generic", "discord", "teams", "ntfy", "email").
					withTrailing("   # slack|generic|discord|teams|ntfy|email"),
				field("public_url", `""`, "absolute http(s) origin", ApplyLive,
					"The origin links in outbound messages point at. Empty uses http://<server.addr>, which works on this machine only.").
					withNotes(
						"# The origin links in messages point at, e.g. the https name a phone opens",
						"# Delta Agent under. Empty: http://<server addr>, which works on this machine only.",
					),
				field("agent_waiting_every_reason", `false`, "true or false", ApplyLive,
					"Send agent_waiting for every reason an Agent thread needs its person, not only when it went on by itself.").
					withNotes(
						"# Off, agent_waiting says only that a thread that went on by itself waits.",
						"# On, it is also sent for every other reason of Needs you: a reply to choose,",
						"# a failed reply, an approval, a plan, and a task that asks, waits for",
						"# permission or at a spend limit, is out of usage, is in review or failed.",
						"# Some of those a task notification says too.",
					),
				field("schedule_blocked_after", `2`, "integer >= 0; 0 turns the alert off", ApplyRestart,
					"How many consecutive skips behind the same live task raise one schedule_blocked notification.").
					withNotes(
						"# A schedule skips a run while its previous task is still live. After this many",
						"# skips in a row behind the same task, Delta Agent raises one desktop notification",
						"# and one schedule_blocked webhook for that task. 0 turns the alert off.",
						"# spend_alert is a spend limit's early warning, a limit reached, or a task",
						"# paused or stopped at its task limit (Delta Agent dashboard, Spend limits).",
						"# bake_off_ready is a bake-off whose contenders have all settled, once each.",
						"# agent_schedule is a scheduled Agent question that was answered, failed or was",
						"# skipped. It holds no question or answer unless the person who made it chose so.",
						"# agent_waiting is an Agent thread that went on after a task it started, and now",
						"# waits for its person. It names no thread, task or project.",
					),
			},
		},
		{
			Path:         "notifications.webhooks",
			Description:  "Additional outbound webhook destinations, declared as [[notifications.webhooks]] tables. Each needs a unique lower-case slug name and a URL; the URL is never printed by config show.",
			DefaultStyle: "example",
			Example: []string{
				"# More destinations, each with its own name, format and events. A name is a",
				"# lower-case slug; the delivery log and the API use it instead of the URL.",
				"# [[notifications.webhooks]]",
				"# name = \"ops\"",
				"# url = \"https://example.com/hooks/platform\"",
				"# format = \"generic\"     # slack|generic|discord|teams|ntfy|email",
				"# events = [\"needs_input\", \"failed\"]",
				"# projects = []          # project ids; empty: every project",
				"# digest = \"\"            # \"30m\", \"1h\" … \"24h\" batch into one message; empty: at once",
				"# ignore_quiet_hours = false",
				"# Email goes over SMTP: url = \"smtp://user:pass@smtp.example.com:587?from=platform@example.com&to=me@example.com\"",
				"# (STARTTLS), or smtps:// for TLS on port 465.",
			},
			Fields: []FieldDef{
				field("name", `""`, "lower-case slug (a-z, 0-9, - and _, at most 40); unique", ApplyLive,
					"Required. The destination's name; the delivery log and API use it instead of the URL."),
				field("url", `""`, "http(s) URL, or smtp(s) URL for format email", ApplyLive,
					"Required. The destination endpoint. It is a secret in practice and is redacted wherever it is shown.").secret(),
				field("format", `"slack"`, `"slack", "generic", "discord", "teams", "ntfy" or "email"; empty uses "slack"`, ApplyLive,
					"The payload shape.").values("slack", "generic", "discord", "teams", "ntfy", "email"),
				field("events", `[]`, "list of events: needs_input, review, done, failed, schedule_blocked, pause, spend_alert, bake_off_ready, agent_schedule, agent_waiting; empty sends all", ApplyLive,
					"The task transitions delivered to this destination."),
				field("projects", `[]`, "list of project ids; empty includes every project", ApplyLive,
					"Limits the destination to these projects."),
				field("digest", `""`, `"" or a duration from 5m to 24h (e.g. "30m", "1h")`, ApplyLive,
					"Batches the destination's notifications into one message per interval; empty sends each at once."),
				field("ignore_quiet_hours", `false`, "true or false", ApplyLive,
					"Send during quiet hours too."),
			},
		},
		{
			Path:        "notifications.quiet_hours",
			Description: "Quiet hours that hold webhook and push notifications and silence desktop alerts.",
			Fields: []FieldDef{
				field("enabled", `false`, "true or false", ApplyLive,
					"Hold notifications during the daily window or whole days.").
					withNotes(
						"# Hold webhook and push notifications at night and on whole days; what was",
						"# held goes out as one digest per destination when the quiet time ends.",
					),
				field("start", `"22:00"`, "24-hour HH:MM time", ApplyLive,
					"Start of the quiet window; may cross midnight. Give both start and end, or neither for whole days only."),
				field("end", `"07:00"`, "24-hour HH:MM time", ApplyLive,
					"End of the quiet window; may cross midnight."),
				field("all_day", `[]`, "list of weekdays: mon, tue, wed, thu, fri, sat, sun (not all seven)", ApplyLive,
					"Weekdays quiet from 00:00 to 24:00.").
					values("mon", "tue", "wed", "thu", "fri", "sat", "sun").
					withTrailing("           # e.g. [\"sat\", \"sun\"]"),
				field("timezone", `""`, "IANA time zone name; empty uses this machine's zone", ApplyLive,
					"The zone quiet hours are read in.").
					withTrailing("          # IANA name; empty: this machine's zone"),
			},
		},
		{
			Path:        "notifications.desktop",
			Description: "Routes the herdr popup and in-tab browser notifications.",
			Fields: []FieldDef{
				field("projects", `[]`, "list of project ids; empty includes every project", ApplyLive,
					"Limits desktop alerts to these projects.").
					withNotes(
						"# The herdr popup ([ui] notifications) and a Delta Agent tab's browser alert.",
						"# Quiet hours silence them (they are dropped, not held) unless",
						"# ignore_quiet_hours is true.",
					).withTrailing("           # project ids; empty: every project"),
				field("ignore_quiet_hours", `false`, "true or false", ApplyLive,
					"Show desktop alerts during quiet hours too; otherwise quiet hours drop them."),
			},
		},
		{
			Path:        "network",
			Description: "Outbound integration policy.",
			Fields: []FieldDef{
				field("offline", `false`, "true or false", ApplyLive,
					"Block Delta Agent's outbound integrations. Agent CLIs and task commands use their own network settings.").
					withNotes("# Block Delta Agent's outbound integrations. Agent CLIs and task commands use their own network settings."),
			},
		},
		{
			Path:        "pricing",
			Description: "List prices for agents that report no cost, from the models.dev catalog.",
			Fields: []FieldDef{
				field("refresh", `true`, "true or false", ApplyLive,
					"Fetch the public models.dev catalog at most once a day so new models are priced; false makes no request.").
					withNotes(
						"# List prices for agents that report no cost (Codex, Antigravity CLI, OpenCode on a subscription).",
						"# The binary carries a snapshot; refresh fetches the public models.dev catalog",
						"# at most once a day so new models are priced. false makes no request.",
					).value(func(c Config) any { return c.Pricing.RefreshEnabled() }),
				field("url", `"https://models.dev/api.json"`, "http(s) URL", ApplyRestart,
					"The models.dev-format catalog URL."),
				field("cache_path", `""`, "path; empty uses <data dir>/pricing.json", ApplyRestart,
					"Where the fetched catalog is kept.").
					withTrailing("        # default: <data dir>/pricing.json"),
			},
		},
		{
			Path:        "updates",
			Description: "The opt-in release check that tells you when a newer Delta Agent release exists.",
			Fields: []FieldDef{
				field("check", `false`, "true or false", ApplyLive,
					"Fetch the public release manifest at most once a day to see whether a newer release exists; off by default, and no request is made while network.offline is true.").
					withNotes(
						"# Opt-in release check: when check is true, fetch the public release manifest",
						"# at most once a day with standard HTTP headers and no identifiers. Off by",
						"# default, and no request is made while [network] offline is true.",
					),
				field("url", `""`, "http(s) URL; empty uses the release manifest URL the build shipped with", ApplyRestart,
					"The public release manifest (latest.json) the release check reads. Empty takes the URL the binary was released with; a build without one reports the check unavailable.").
					withTrailing("        # empty: the URL the binary was released with"),
			},
		},
		{
			Path:        "support",
			Description: "Where Report a problem and `delta-agent bug-report` send people to file an issue.",
			Fields: []FieldDef{
				field("issue_url", `"`+PublicIssueURL+`"`, "http(s) issue tracker URL with no credentials; \"\" switches the form off", ApplyRestart,
					"A GitHub, GitLab, Gitea or Forgejo issues page or new-issue form. Left out, an official release uses Delta Agent's public issues, and a build from source has no tracker. An explicit \"\" switches the form off and offers the report text to copy instead.").
					withNotes(
						"# Where Report a problem and `delta-agent bug-report` send you to file an issue:",
						"# a GitHub, GitLab, Gitea or Forgejo issues page. The form opens with the",
						"# environment filled in; nothing is sent until you submit it, and you attach",
						"# the bundle yourself. Left out, an official release uses Delta Agent's public",
						"# issues, and a build from source offers the report's text to copy. Set to \"\",",
						"# every build offers only the text.",
					).commented(),
			},
		},
		{
			Path:        "voice",
			Description: "Dictation in the Agent chat: the speech-to-text endpoint recorded speech is sent to. Off while transcribe_url is empty. Settings › Server changes the endpoint live, holds a hosted key sealed and tests the endpoint.",
			Fields: []FieldDef{
				field("transcribe_url", `""`, "https:// URL (http:// only for a loopback host) with no credentials; empty turns dictation off", ApplyLive,
					"An OpenAI-compatible transcription endpoint, such as whisper.cpp's server on this machine. Each recording is sent here when the person stops it; a loopback endpoint keeps audio on this machine and also works in offline mode.").
					withNotes(
						"# Dictation in the Agent chat. Off while transcribe_url is empty. A recording is",
						"# sent here when the person stops it, and the text comes back to their composer to",
						"# edit; audio is never stored. An endpoint on this machine (such as whisper.cpp's",
						"# server with --inference-path /v1/audio/transcriptions) keeps audio here and also",
						"# works offline; a hosted one receives every recording. People are told where",
						"# audio goes before their first recording. Settings > Server changes these four",
						"# keys live, keeps a hosted key sealed and tests the endpoint.",
					).withTrailing("        # e.g. \"http://127.0.0.1:8178/v1/audio/transcriptions\"; empty: off"),
				field("provider", `""`, "one line of at most 60 characters; empty shows the endpoint's host", ApplyLive,
					"The name people see for where their audio goes, such as \"whisper.cpp on this server\"."),
				field("model", `""`, "string; empty sends none", ApplyLive,
					"The model field of each request; hosted APIs require one (such as \"whisper-1\"), whisper.cpp ignores it."),
				field("language", `""`, "two- or three-letter ISO 639 code; empty lets the engine detect it", ApplyLive,
					"The language people speak, as a hint to the engine."),
				field("api_key_file", `""`, "path; empty sends no key", ApplyRestart,
					"A file holding a hosted endpoint's API key, sent as a bearer token. Read for each recording and never returned or logged; keep the file readable only by the server's user. A key set under Settings › Server is stored sealed and sent instead, to the endpoint it was set for.").
					withTrailing("          # a hosted endpoint's key; Settings > Server can hold one sealed instead"),
			},
		},
		{
			Path:        "auth",
			Description: "Sign-in requirements once user accounts exist.",
			Fields: []FieldDef{
				field("require", `"any"`, `"any" or "strong"`, ApplyLive,
					`How people sign in: "any" accepts a password, passkey or single sign-on; "strong" refuses a password alone except for 24 hours after an admin sets it.`).
					values("any", "strong").withNotes(
					"# How people sign in once user accounts exist. \"any\": a password, a passkey or",
					"# single sign-on. \"strong\": a passkey or single sign-on; a password alone is",
					"# refused, except for 24 hours after an admin or `delta-agent user passwd` sets it.",
					"# Settings > Users changes this live.",
				),
			},
		},
		{
			Path:        "auth.oidc",
			Description: "Single sign-on through an OpenID Connect provider (authorization code with PKCE).",
			Fields: []FieldDef{
				field("issuer", `""`, "https:// URL (http:// only for a loopback host); empty turns single sign-on off", ApplyLive,
					"The OpenID Connect provider's issuer URL. Register <the address you open Delta Agent at>/api/auth/oidc/callback as a redirect URI.").
					withNotes(
						"# Single sign-on through an OpenID Connect provider (authorization code with",
						"# PKCE). Register <the address you open Delta Agent at>/api/auth/oidc/callback as a",
						"# redirect URI. The client secret is set under Settings > Users, which stores it",
						"# sealed; a public client needs none.",
					).withTrailing("             # e.g. \"https://accounts.google.com\"; empty: off"),
				field("client_id", `""`, "string", ApplyLive,
					"Required when issuer is set."),
				field("label", `""`, "string, at most 40 characters; empty uses the issuer's host", ApplyLive,
					`The label on the sign-in button ("Sign in with <label>").`).
					withTrailing("              # the button says \"Sign in with <label>\""),
				field("scopes", `["openid", "email", "profile"]`, "list of OAuth scopes; openid is always included", ApplyLive,
					"Scopes asked for; empty uses openid, email and profile.").omitted(),
				field("allowed_domains", `[]`, "list of email domains (no @, /, : or spaces)", ApplyLive,
					"Verified email domains that may sign in; empty allows any.").
					withTrailing("    # verified email domains that may sign in; empty: any"),
				field("allowed_groups", `[]`, "list of group names", ApplyLive,
					"One of these must be in the ID token's groups_claim; empty allows any.").
					withTrailing("     # one of these must be in the ID token's groups_claim"),
				field("groups_claim", `"groups"`, "string claim name", ApplyLive,
					"The ID token claim carrying the allowed groups."),
				field("accounts", `"link"`, `"link" or "create"`, ApplyLive,
					`How single sign-on treats an unknown identity: "link" signs in only existing accounts (matched by verified email or linked under Settings › Your account); "create" creates a new account.`).
					values("link", "create").
					withTrailing("       # link: only accounts that exist (by verified email, or").
					withAfter("                        # linked under Settings > Your account); create: a new one"),
				field("default_role", `"viewer"`, `"viewer" or "operator"`, ApplyLive,
					"The role of an account single sign-on creates; admins are always made by hand.").
					values("viewer", "operator").
					withTrailing(" # an account single sign-on creates: viewer or operator"),
				field("client_secret", `""`, "not accepted in config.toml; set it under Settings › Users", ApplyRestart,
					"Refused here because config.toml is readable by agents; set it under Settings › Users, which stores it sealed.").omitted(),
			},
		},
	}
}
