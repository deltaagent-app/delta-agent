package api

// One checked list of which Work features an agent in Agent mode can use,
// anchored to every HTTP route server.go registers.
//
// Each feature belongs to one of three groups:
//
//   - groupAgentTool: an Agent-mode tool that follows the person's role,
//     project links, agent level, settings and limits.
//   - groupAlwaysCard: a sensitive feature that an agent may propose, but only
//     the person can approve in their signed-in session; no agent level,
//     setting or automatic rule skips the card, Autopilot included.
//   - groupNoTool: something an agent cannot sensibly propose as a Work tool
//     (approving cards, signing in to accounts, raw browser/device transports
//     or retired endpoints), with the written reason.
//
// TestWorkFeaturesCoverEveryRoute fails when a route is added to server.go
// without being placed in one of the three groups here. Match exact routes as
// registered in server.go (no wildcards), so a new route never slips past under
// a prefix entry.

type workFeatureGroup string

const (
	groupAgentTool  workFeatureGroup = "agent_tool"
	groupAlwaysCard workFeatureGroup = "always_card"
	groupNoTool     workFeatureGroup = "no_tool"
)

// Planned backlog issues by exact title (no tracker ticket ids in the public
// tree; see scripts/check-private.sh).
const (
	planLabelsAndViews = "Let agents list issue labels and change saved views"

	// Sensitive features: always proposed on a card that no level or setting skips.
	planOtherDecisionsCard        = "Let agents recommend on secret requests and propose the other decisions of a task"
	planDeleteRecordsCard         = "Let agents propose deleting library items, automations, checks, saved views, artifacts and samples"
	planAdminSecretsBackupsCard   = "Let agents propose changes to members, connections, secrets, runners, server settings and backups"
	planAgentsAndModelsCard       = "Let agents propose new and deleted agents, the level of a shared agent and model preferences"
	planLimitResetBranchMergeCard = "Let agents propose using a limit reset and merging a branch that has no task"
)

var plannedFeatureIssues = []string{
	planLabelsAndViews,
	planOtherDecisionsCard,
	planDeleteRecordsCard,
	planAdminSecretsBackupsCard,
	planAgentsAndModelsCard,
	planLimitResetBranchMergeCard,
}

type workFeature struct {
	feature string
	group   workFeatureGroup
	routes  []string
	// tools names the built Agent-mode actions in internal/orchestrator.
	tools []string
	// planned names the backlog issue when the tool is not built yet.
	planned string
	// reason explains why a groupNoTool entry has no tool.
	reason string
}

var workFeatures = []workFeature{
	// --- Built Agent tools (and planned extensions on the same routes) ---------

	{
		feature: "List open projects linked to the agent",
		group:   groupAgentTool,
		routes:  []string{"GET /api/projects"},
		tools:   []string{"list_projects"},
	},
	{
		feature: "List archived projects",
		group:   groupAgentTool,
		routes:  []string{"GET /api/projects"},
		tools:   []string{"list_projects"},
	},
	{
		feature: "Create or clone a Work project",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/projects",
			"POST /api/projects/clone",
			"GET /api/projects/clone/options",
			"GET /api/projects/clone/jobs/{id}",
			"DELETE /api/projects/clone/jobs/{id}",
		},
		tools: []string{"create_project"},
	},
	{
		feature: "Read project run cost and usage over a date range",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/projects/{id}/insights",
			"GET /api/projects/insights",
		},
		tools: []string{"get_usage"},
	},
	{
		feature: "Read full project and cross-project insights",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/projects/{id}/insights",
			"GET /api/projects/insights",
		},
		tools: []string{"get_insights"},
	},
	{
		feature: "List and read project issues",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/issues",
			"GET /api/issues/{id}",
		},
		tools: []string{"list_issues", "get_issue"},
	},
	{
		feature: "Create, update, assign, comment on, triage, close, cancel and reopen issues, and save views",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/issues",
			"PATCH /api/issues/{id}",
			"POST /api/issues/{id}/move",
			"POST /api/issues/{id}/comments",
			"POST /api/issues/{id}/accept",
			"POST /api/issues/{id}/dismiss",
			"POST /api/issue-views",
		},
		tools: []string{"create_issue", "update_issue", "comment_issue", "triage_issue", "close_issue", "cancel_issue", "reopen_issue", "save_view"},
	},
	{
		feature: "List and read tasks, counts, titles and latest task reply",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/tasks",
			"GET /api/tasks/counts",
			"GET /api/tasks/titles",
			"GET /api/tasks/{id}",
			"GET /api/tasks/{id}/conversation",
		},
		tools: []string{"list_tasks", "get_task"},
	},
	{
		feature: "Start a task for an issue, standalone work or a read-only code question",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/issues/{id}/start",
			"POST /api/tasks",
		},
		tools: []string{"start_issue", "start_task", "ask_code"},
	},
	{
		feature: "Steer, answer, retry, stop and order queued tasks",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/tasks/{id}/messages",
			"POST /api/tasks/{id}/answer",
			"POST /api/tasks/{id}/retry",
			"POST /api/tasks/{id}/stop",
			"POST /api/queue/order",
		},
		tools: []string{"reply_task", "ask_code", "answer_task", "retry_task", "stop_task", "reorder_queue"},
	},
	{
		feature: "Push a task branch, finish a checked task on Autopilot, or mark a task done on judgement",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/tasks/{id}/pr",
			"POST /api/tasks/{id}/merge",
			"POST /api/tasks/{id}/done",
		},
		tools: []string{"push_task", "finish_task", "close_task"},
	},
	{
		feature: "Read and save personal notes remembered across threads",
		group:   groupAgentTool,
		routes:  []string{"GET /api/thread-agents/{agent}/notes"},
		tools:   []string{"list_notes", "save_note"},
	},
	{
		feature: "Draft, revise and inspect multi-step issue plans in a thread",
		group:   groupAgentTool,
		routes:  []string{"PUT /api/threads/{id}/plans/{plan}"},
		tools:   []string{"draft_plan", "revise_plan", "get_plan"},
	},
	{
		feature: "List and read skills, memories, templates, learnings and artifacts",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/templates",
			"GET /api/templates/{id}",
			"GET /api/skills",
			"GET /api/skills/{id}",
			"GET /api/skills/{id}/files",
			"GET /api/skills/{id}/file",
			"GET /api/memories",
			"GET /api/memories/{id}",
			"GET /api/learnings",
			"GET /api/artifacts",
			"GET /api/artifacts/{id}",
			"GET /api/artifacts/{id}/revisions",
			"GET /api/artifacts/{id}/revisions/{version}",
			"GET /api/tasks/{id}/learnings",
			"GET /api/tasks/{id}/artifacts",
		},
		tools: []string{"list_library", "get_library"},
	},
	{
		feature: "Create and edit skills, memories and templates, and accept or dismiss a learning",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/templates",
			"PATCH /api/templates/{id}",
			"POST /api/skills",
			"PATCH /api/skills/{id}",
			"POST /api/memories",
			"PATCH /api/memories/{id}",
			"POST /api/learnings/{id}/accept",
			"POST /api/learnings/{id}/dismiss",
		},
		tools: []string{"save_skill", "save_memory", "save_template", "decide_learning"},
	},
	{
		feature: "Write artifacts, restore their versions, compare them and list a task's slash skills",
		group:   groupNoTool,
		routes: []string{
			"POST /api/artifacts",
			"PATCH /api/artifacts/{id}",
			"POST /api/artifacts/{id}/restore",
			"GET /api/artifacts/{id}/diff",
			"GET /api/tasks/{id}/skills",
		},
		reason: "artifacts are deliverables that tasks write, so an agent asks a task to change one; it reads versions with get_library, and a task's slash skills are for the person's message box",
	},

	{
		feature: "Read waiting items, subscription usage limits, dashboard, queue and task search",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/waiting",
			"GET /api/limits",
			"GET /api/dashboard",
			"GET /api/queue",
			"GET /api/search",
		},
		tools: []string{"get_waiting", "get_limits", "search_work", "list_tasks"},
	},
	{
		feature: "Read members, connections and remote runners without secrets",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/me",
			"GET /api/users",
			"GET /api/users/directory",
			"GET /api/connections",
			"GET /api/connections/catalog",
			"GET /api/connections/{id}",
			"GET /api/projects/{id}/connections/{connection_id}/tools",
			"GET /api/runners",
			"GET /api/runners/{id}",
			"GET /api/runners/{id}/limits",
			"GET /api/runners/{id}/agent-versions",
		},
		tools: []string{"list_members", "list_connections", "list_runners"},
	},

	// --- Planned Agent tools ---------------------------------------------------

	{
		feature: "Read project merge requests, branches, checkout status, cleanable worktrees and task diff summaries",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/pull-requests",
			"GET /api/pull-requests/status",
			"GET /api/pull-requests/statuses",
			"GET /api/branches",
			"GET /api/branches/pr",
			"GET /api/projects/{id}/git-status",
			"GET /api/projects/{id}/checkout",
			"GET /api/projects/{id}/merged-tasks",
			"GET /api/tasks/{id}/diff",
			"GET /api/tasks/{id}/branch",
			"GET /api/tasks/{id}/pr",
		},
		tools: []string{"list_merge_requests", "list_branches", "get_checkout_status", "get_task_diff"},
	},
	{
		feature: "Fetch, fast-forward pull, switch main checkout branch and clean up merged branches and worktrees",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/projects/{id}/fetch",
			"POST /api/projects/{id}/pull",
			"POST /api/projects/{id}/checkout",
			"POST /api/tasks/{id}/cleanup",
			"POST /api/branches/cleanup",
			"POST /api/branches/cleanup-merged",
		},
		tools: []string{"fetch_project", "pull_branch", "switch_branch", "clean_up_branches"},
	},
	{
		feature: "Start tasks with rubric, skills, memories, template, dependencies, worktree, branch and runner options",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/tasks",
			"POST /api/issues/{id}/start",
			"GET /api/repos",
			"GET /api/agents",
			"GET /api/agents/{kind}/models",
		},
		tools: []string{"start_issue", "start_task", "list_task_options"},
	},
	{
		feature: "Edit queued tasks, start a queued task now, link tasks to issues, follow up and hand back subtask results",
		group:   groupAgentTool,
		routes: []string{
			"PATCH /api/tasks/{id}",
			"POST /api/tasks/{id}/start",
			"POST /api/issues/{id}/tasks",
			"DELETE /api/issues/{id}/tasks/{task_id}",
			"POST /api/tasks/{id}/followup",
			"GET /api/tasks/{id}/handback",
			"POST /api/tasks/{id}/handback",
		},
		tools: []string{"edit_task", "start_queued_task", "link_task", "unlink_task", "follow_up_task", "hand_back_subtasks"},
	},
	{
		feature: "List issue labels and change saved issue views",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/issues/labels",
			"GET /api/issue-views",
			"PATCH /api/issue-views/{id}",
		},
		planned: planLabelsAndViews,
	},
	{
		feature: "Run project checks on a settled task, read checks and manage rubrics",
		group:   groupAgentTool,
		routes: []string{
			"POST /api/tasks/{id}/checks/run",
			"GET /api/checks",
			"GET /api/checks/{id}",
			"GET /api/rubrics",
			"POST /api/rubrics",
			"GET /api/rubrics/{id}",
			"PATCH /api/rubrics/{id}",
		},
		tools: []string{"run_checks", "list_checks", "list_rubrics", "save_rubric"},
	},
	{
		feature: "Create, compare and keep bake-offs",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/bake-offs",
			"POST /api/bake-offs",
			"GET /api/bake-offs/{id}",
			"POST /api/bake-offs/{id}/keep",
		},
		tools: []string{"get_bake_off", "create_bake_off", "keep_bake_off"},
	},
	{
		feature: "List, read, run and pause schedules and triggers",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/schedules",
			"GET /api/schedules/{id}",
			"POST /api/schedules/{id}/run",
			"POST /api/schedules/{id}/pause",
			"GET /api/triggers",
			"GET /api/triggers/{id}",
			"PATCH /api/triggers/{id}",
			"POST /api/triggers/{id}/run",
		},
		tools: []string{"list_automations", "get_automation", "run_automation", "pause_automation"},
	},
	{
		feature: "Create, edit, preview and resume schedules and triggers",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/schedules",
			"POST /api/schedules/preview",
			"PATCH /api/schedules/{id}",
			"POST /api/schedules/{id}/resume",
			"POST /api/triggers",
			"PATCH /api/triggers/{id}",
		},
		tools: []string{"save_schedule", "save_trigger", "resume_automation"},
	},
	{
		feature: "Read project settings, spend limits and spend",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/projects/{id}",
			"GET /api/projects/{id}/container-image",
			"GET /api/projects/{id}/cost-policy",
			"GET /api/projects/{id}/sandbox",
			"GET /api/spend-policy",
			"GET /api/issues/settings",
			"GET /api/issues/tracker",
		},
		tools: []string{"get_project_settings"},
	},
	{
		feature: "Propose changes to project details, modules, container, archiving and spend limits",
		group:   groupAlwaysCard,
		routes: []string{
			"PATCH /api/projects/{id}",
			"PUT /api/projects/{id}/cost-policy",
			"PUT /api/spend-policy",
		},
		tools: []string{"change_project_settings", "change_spend_limits"},
	},
	{
		feature: "Pause or resume a project, stop all its running tasks and watch tasks",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/pause",
			"POST /api/pause",
			"POST /api/resume",
			"GET /api/stop-all",
			"POST /api/stop-all",
			"GET /api/tasks/{id}/watchers",
			"PUT /api/tasks/{id}/watch",
			"DELETE /api/tasks/{id}/watch",
		},
		tools: []string{"list_projects", "pause_project", "resume_project", "stop_all_tasks", "watch_task"},
	},
	{
		feature: "Read task permission modes and subscription switch options",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/permission-modes",
			"GET /api/tasks/{id}/switch-options",
		},
		tools: []string{"get_task_choices"},
	},
	{
		feature: "Read the names of the secrets of projects and of shared ones, never a value",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/secrets",
			"GET /api/secrets/{id}",
		},
		tools: []string{"list_secrets"},
	},
	{
		feature: "Read personal secret metadata, server settings, health checks, updates, backups, webhooks and external pack sources without secrets",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/me/secrets",
			"GET /api/registry-logins",
			"GET /api/settings",
			"GET /api/setup",
			"GET /api/updates",
			"POST /api/updates/check",
			"GET /api/health/checks",
			"GET /api/health/diagnostics",
			"GET /api/admin/sign-in",
			"POST /api/admin/sign-in/oidc-check",
			"GET /api/admin/voice",
			"POST /api/admin/voice/test",
			"GET /api/admin/backups",
			"GET /api/agent-accounts",
			"GET /api/agent-billing",
			"GET /api/webhooks/destinations",
			"GET /api/webhooks/deliveries",
			"GET /api/packs/starters",
			"POST /api/packs/preview",
			"GET /api/skill-sources",
			"POST /api/skill-sources/scan",
			"GET /api/projects/{id}/importable",
		},
		planned: planAdminSecretsBackupsCard,
	},
	{
		feature: "Read how far the person's own agents go without asking",
		group:   groupAgentTool,
		routes:  []string{"GET /api/thread-agents"},
		tools:   []string{"list_agents"},
	},
	{
		feature: "Read the rules that answer permission dialogs",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/dialog-rules",
			"GET /api/dialog-rules/{id}",
		},
		tools: []string{"list_dialog_rules"},
	},
	{
		feature: "Read the activity of agents, what their chats can start on and model preferences",
		group:   groupAgentTool,
		routes: []string{
			"GET /api/thread-agents/{agent}/choices",
			"GET /api/thread-agents/{agent}/activity",
			"GET /api/me/model-preferences",
			"GET /api/me/model-preferences/effective",
		},
		planned: planAgentsAndModelsCard,
	},

	// --- Always a card: sensitive features no level or setting skips -----------

	{
		feature: "Propose adding or removing protected branches of a project",
		group:   groupAlwaysCard,
		routes:  []string{"PATCH /api/projects/{id}"},
		tools:   []string{"change_protected_branches"},
	},
	{
		feature: "Propose a new or changed project check, a command that Delta Agent runs",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/checks",
			"PATCH /api/checks/{id}",
		},
		tools: []string{"propose_check"},
	},
	{
		feature: "Recommend an answer to a permission request of a task, on the request the person answers",
		group:   groupAlwaysCard,
		routes:  []string{"POST /api/tasks/{id}/answer"},
		tools:   []string{"recommend_answer"},
	},
	{
		feature: "Propose another permission mode for a queued task, within what its project gives",
		group:   groupAlwaysCard,
		routes:  []string{"PATCH /api/tasks/{id}"},
		tools:   []string{"change_task_permission"},
	},
	{
		feature: "Propose another subscription for a task that a usage limit stopped",
		group:   groupAlwaysCard,
		routes:  []string{"POST /api/tasks/{id}/switch"},
		tools:   []string{"switch_subscription"},
	},
	{
		feature: "Propose lifting the pause of a task at its spend limit",
		group:   groupAlwaysCard,
		routes:  []string{"POST /api/tasks/{id}/messages"},
		tools:   []string{"lift_spend_pause"},
	},
	{
		feature: "Propose confirming a criterion of a task's definition of done, with the evidence",
		group:   groupAlwaysCard,
		routes:  []string{"POST /api/tasks/{id}/rubric"},
		tools:   []string{"confirm_criterion"},
	},
	{
		feature: "Recommend decisions on secret requests, or propose a permission mode for a new task, a runner move and keep-open",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/secret-requests/{id}/approve",
			"POST /api/secret-requests/{id}/deny",
			"POST /api/secret-requests/{id}/revoke",
			"POST /api/sandbox-questions/{id}/answer",
			"POST /api/tasks",
			"POST /api/tasks/{id}/move",
			"PUT /api/tasks/{id}/keep-open",
		},
		planned: planOtherDecisionsCard,
	},
	{
		feature: "Propose deleting tasks, issues and projects",
		group:   groupAlwaysCard,
		routes: []string{
			"DELETE /api/tasks/{id}",
			"DELETE /api/issues/{id}",
			"DELETE /api/projects/{id}",
		},
		tools: []string{"delete_tasks", "delete_issues", "delete_project"},
	},
	{
		feature: "Propose deleting library items, automations, checks, saved views, artifacts and sample projects",
		group:   groupAlwaysCard,
		routes: []string{
			"DELETE /api/projects/{id}/sample",
			"DELETE /api/templates/{id}",
			"DELETE /api/issue-views/{id}",
			"DELETE /api/skills/{id}",
			"DELETE /api/memories/{id}",
			"DELETE /api/schedules/{id}",
			"DELETE /api/triggers/{id}",
			"DELETE /api/rubrics/{id}",
			"DELETE /api/checks/{id}",
			"DELETE /api/artifacts/{id}",
		},
		planned: planDeleteRecordsCard,
	},
	{
		feature: "Propose a new secret or connection, or a change of one; the person types the values on the card",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/connections",
			"PATCH /api/connections/{id}",
			"POST /api/secrets",
			"PATCH /api/secrets/{id}",
		},
		tools: []string{"save_secret", "save_connection"},
	},
	{
		feature: "Propose changes to members, roles, personal secrets, deleting connections and secrets, runners, external trackers, server settings, imports and backups",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/users",
			"PATCH /api/users/{id}",
			"DELETE /api/users/{id}",
			"PATCH /api/me",
			"PATCH /api/me/notifications",
			"POST /api/connections/catalog/{template}",
			"DELETE /api/connections/{id}",
			"PATCH /api/projects/{id}/connections/{connection_id}",
			"PUT /api/projects/{id}/connections/{connection_id}/tools",
			"POST /api/projects/{id}/connections/{connection_id}/tools/refresh",
			"DELETE /api/secrets/{id}",
			"POST /api/me/secrets",
			"PATCH /api/me/secrets/{id}",
			"DELETE /api/me/secrets/{id}",
			"POST /api/triggers/{id}/rotate",
			"POST /api/registry-logins",
			"PATCH /api/registry-logins/{id}",
			"DELETE /api/registry-logins/{id}",
			"POST /api/runners",
			"PATCH /api/runners/{id}",
			"DELETE /api/runners/{id}",
			"POST /api/runners/{id}/token",
			"PATCH /api/issues/settings",
			"PUT /api/issues/tracker",
			"DELETE /api/issues/tracker",
			"POST /api/issues/tracker/test",
			"POST /api/issues/tracker/sync",
			"POST /api/issues/{id}/external",
			"PATCH /api/settings",
			"POST /api/settings/reset",
			"POST /api/health/fix",
			"PATCH /api/admin/sign-in",
			"PUT /api/admin/sign-in/oidc-secret",
			"DELETE /api/admin/sign-in/oidc-secret",
			"PATCH /api/admin/voice",
			"PUT /api/admin/voice/key",
			"DELETE /api/admin/voice/key",
			"PUT /api/agent-accounts",
			"PUT /api/agent-billing",
			"POST /api/admin/backup",
			"DELETE /api/admin/backups/{name}",
			"POST /api/webhooks/test",
			"POST /api/webhooks/deliveries/{id}/redeliver",
			"POST /api/notifications/held/release",
			"POST /api/packs/import",
			"POST /api/skill-sources",
			"POST /api/skill-sources/{id}/pull",
			"POST /api/projects/{id}/import",
		},
		planned: planAdminSecretsBackupsCard,
	},
	{
		feature: "Propose the level, limits, permissions and pause of the person's own agents",
		group:   groupAlwaysCard,
		routes: []string{
			"PATCH /api/thread-agents/builtin",
			"PATCH /api/thread-agents/{agent}",
			"PUT /api/thread-agents/{agent}/pause",
		},
		tools: []string{"change_agent_rules"},
	},
	{
		feature: "Propose the permission modes of a project and whether merged tasks are marked done",
		group:   groupAlwaysCard,
		routes:  []string{"PATCH /api/projects/{id}"},
		tools:   []string{"change_project_permissions"},
	},
	{
		feature: "Propose a new, changed or removed rule that answers permission dialogs",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/dialog-rules",
			"PATCH /api/dialog-rules/{id}",
			"DELETE /api/dialog-rules/{id}",
		},
		tools: []string{"change_dialog_rule"},
	},
	{
		feature: "Propose a new or deleted agent, the person's own level for an agent that somebody shares, and model preferences",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/thread-agents",
			"DELETE /api/thread-agents/{agent}",
			"PUT /api/thread-agents/{agent}/level",
			"PUT /api/me/model-preferences",
		},
		planned: planAgentsAndModelsCard,
	},
	{
		feature: "Propose using up a provider's limit reset, or merging or opening a request for a branch that has no task",
		group:   groupAlwaysCard,
		routes: []string{
			"POST /api/limits/reset",
			"POST /api/branches/merge",
			"POST /api/branches/pr",
		},
		planned: planLimitResetBranchMergeCard,
	},

	// --- No tool: with the written reason --------------------------------------

	{
		feature: "Read the person's notification settings and held alerts",
		group:   groupNoTool,
		routes: []string{
			"GET /api/me/notifications",
			"GET /api/notifications/held",
		},
		reason: "Where a person's notifications go (push, webhooks, quiet hours) is set up and read on their own screen; an agent only watches or unwatches a task for them.",
	},
	{
		feature: "Approve, reject or undo action cards, plan outlines, issue proposals and proposed agent setups",
		group:   groupNoTool,
		routes: []string{
			"POST /api/threads/{id}/actions/{action}",
			"POST /api/threads/{id}/actions/{action}/undo",
			"DELETE /api/threads/{id}/plans/{plan}",
			"POST /api/threads/{id}/plans/{plan}/approve",
			"POST /api/threads/{id}/plans/{plan}/starts",
			"GET /api/threads/{id}/proposals",
			"POST /api/threads/{id}/proposals",
			"POST /api/thread-agent-setups/{project}/approve",
		},
		reason: "Approving, rejecting or undoing a card or plan is the person's own check over the agent; an agent never approves or discards cards.",
	},
	{
		feature: "Choose whether a project runs in the sandbox or on the host, change that, and set the sandbox's hosts, limits and network",
		group:   groupNoTool,
		routes: []string{
			"GET /api/projects/places",
			"PUT /api/projects/{id}/sandbox",
			"PUT /api/projects/{id}/sandbox/personal",
			"GET /api/projects/{id}/sandbox/move",
			"POST /api/projects/{id}/sandbox/move",
			"GET /api/projects/{id}/sandbox/moves",
		},
		reason: "Where a project runs is what holds its agents; an agent neither chooses it nor proposes another choice.",
	},
	{
		feature: "Look at the commits that were kept apart from a task's branch, and use or drop one",
		group:   groupNoTool,
		routes: []string{
			"GET /api/tasks/{id}/kept-commits",
			"GET /api/tasks/{id}/kept-commits/{commit}/diff",
			"POST /api/tasks/{id}/kept-commits/{commit}",
		},
		reason: "An agent rewrote history here, and putting the branch on it can take commits away; a person compares the two and chooses on the task's page.",
	},
	{
		feature: "Sign in to user accounts, manage sessions, passwords, passkeys, OIDC identities, personal API tokens and unlock the secrets key",
		group:   groupNoTool,
		routes: []string{
			"POST /api/auth/session",
			"GET /api/auth/status",
			"POST /api/auth/login",
			"POST /api/auth/logout",
			"POST /api/auth/passkey/options",
			"POST /api/auth/passkey",
			"POST /api/auth/oidc/start",
			"GET /api/auth/oidc/callback",
			"POST /api/admin/operator-token",
			"POST /api/me/password",
			"GET /api/me/sessions",
			"POST /api/me/sessions/sign-out-others",
			"DELETE /api/me/sessions/{id}",
			"GET /api/me/tokens",
			"POST /api/me/tokens",
			"DELETE /api/me/tokens/{id}",
			"GET /api/me/passkeys",
			"POST /api/me/passkeys/options",
			"POST /api/me/passkeys",
			"PATCH /api/me/passkeys/{id}",
			"DELETE /api/me/passkeys/{id}",
			"GET /api/me/identities",
			"POST /api/me/identities/oidc",
			"DELETE /api/me/identities/{id}",
			"GET /api/secrets-key",
			"POST /api/me/secrets-key/unlock",
			"POST /api/me/secrets-key/passkey/options",
			"POST /api/me/secrets-key/passkey",
		},
		reason: "Signing in, managing authentication factors and unlocking the encrypted secrets key require the person's own credentials in their browser.",
	},
	{
		feature: "Sign in to coding-agent accounts and subscriptions",
		group:   groupNoTool,
		routes: []string{
			"GET /api/claude/accounts",
			"POST /api/claude/accounts",
			"DELETE /api/claude/accounts/{id}",
			"GET /api/agent-logins",
			"PUT /api/agent-logins",
			"DELETE /api/agent-logins",
		},
		reason: "Signing in to an agent account or subscription stays on its own screen so credentials never pass through an agent; the agent links to the screen instead.",
	},
	{
		feature: "Accept a coding agent's own one-time warnings for the whole server",
		group:   groupNoTool,
		routes: []string{
			"GET /api/agent-notices",
			"PUT /api/agent-notices/{id}",
		},
		reason: "The warning says what an agent without permission checks can do; a person reads it and answers for it.",
	},
	{
		feature: "Deliver task-scoped secret values to a running coding task",
		group:   groupNoTool,
		routes: []string{
			"GET /api/tasks/{id}/secrets",
			"GET /api/tasks/{id}/secrets/{name}",
			"POST /api/tasks/{id}/secrets/{name}/request",
		},
		reason: "Secret values are read only by a running coding task's own token and must never enter an Agent-mode conversation or prompt.",
	},
	{
		feature: "Ask for a push of a sandboxed task's own branch",
		group:   groupNoTool,
		routes:  []string{"POST /api/tasks/{id}/push-request"},
		reason:  "Only the agent of the task itself asks, with its own token; an agent of Agent mode proposes a push of a task's branch with push_branch.",
	},
	{
		feature: "Use a sandboxed task's connections: call a tool, ask for an API connection and read its values",
		group:   groupNoTool,
		routes: []string{
			"GET /api/tasks/{id}/mcp/{connection}",
			"POST /api/tasks/{id}/mcp/{connection}",
			"POST /api/tasks/{id}/connections/{connection}/request",
			"GET /api/tasks/{id}/connections/{connection}/values/{variable}",
		},
		reason: "Only the agent of the task itself, with its own token: the calls follow that task's permissions, and the values must never enter an Agent-mode conversation.",
	},
	{
		feature: "Browse raw repository files or host directories directly",
		group:   groupNoTool,
		routes: []string{
			"GET /api/projects/{id}/tree",
			"GET /api/projects/{id}/file",
			"GET /api/fs",
		},
		reason: "Agent mode runs without filesystem access and inspects repository code only through an isolated read-only task started with ask_code.",
	},
	{
		feature: "Drive interactive task terminals with raw keystrokes, ANSI streams and pane resizing",
		group:   groupNoTool,
		routes: []string{
			"POST /api/tasks/{id}/keys",
			"GET /api/tasks/{id}/terminal",
			"GET /api/tasks/{id}/screen-capture",
			"POST /api/tasks/{id}/terminal/size",
		},
		reason: "Raw terminal keys, ANSI screens and viewport sizes drive the person's live terminal pane and bug-report captures; agents steer tasks with structured replies and question answers.",
	},
	{
		feature: "Manage Agent-mode chat threads, reports, thread schedules, attachments, voice dictation, sidebar groups and stored notes",
		group:   groupNoTool,
		routes: []string{
			"GET /api/threads",
			"POST /api/threads",
			"GET /api/threads/{id}",
			"PATCH /api/threads/{id}",
			"DELETE /api/threads/{id}",
			"POST /api/threads/{id}/handled",
			"POST /api/threads/{id}/read",
			"POST /api/threads/{id}/unread",
			"POST /api/threads/{id}/messages",
			"PUT /api/threads/{id}/turns/{turn}",
			"GET /api/threads/{id}/files",
			"POST /api/threads/{id}/files",
			"GET /api/threads/{id}/files/{file}",
			"DELETE /api/threads/{id}/files/{file}",
			"PUT /api/threads/{id}/sources",
			"GET /api/threads/{id}/reports",
			"POST /api/threads/{id}/reports",
			"GET /api/threads/{id}/reports/{report}",
			"DELETE /api/threads/{id}/reports/{report}",
			"POST /api/threads/{id}/reports/{report}/job",
			"PUT /api/threads/{id}/reports/{report}/job",
			"POST /api/threads/{id}/reports/{report}/revisions",
			"GET /api/threads/schedules",
			"GET /api/threads/{id}/schedules",
			"POST /api/threads/{id}/schedules",
			"PATCH /api/threads/{id}/schedules/{schedule}",
			"DELETE /api/threads/{id}/schedules/{schedule}",
			"POST /api/threads/{id}/schedules/{schedule}/run",
			"GET /api/voice",
			"POST /api/voice/transcriptions",
			"GET /api/thread-agent-groups",
			"POST /api/thread-agent-groups",
			"PATCH /api/thread-agent-groups/{group}",
			"DELETE /api/thread-agent-groups/{group}",
			"GET /api/thread-agent-setups/{project}",
			"PATCH /api/thread-agent-setups/{project}",
			"DELETE /api/thread-agent-setups/{project}",
			"POST /api/thread-agent-setups/{project}/job",
			"PUT /api/thread-agent-setups/{project}/job",
			"POST /api/thread-agents/links-notice/dismiss",
			"PATCH /api/thread-agents/{agent}/notes",
			"DELETE /api/thread-agents/{agent}/notes",
			"PATCH /api/thread-agents/{agent}/notes/{note}",
			"DELETE /api/thread-agents/{agent}/notes/{note}",
		},
		reason: "These routes drive the person's private Agent-mode conversation UI, dictation, onboarding wizard and manual note edits rather than Work features.",
	},
	{
		feature: "Archived Work named agents and retired project setup scans",
		group:   groupNoTool,
		routes: []string{
			"GET /api/profiles",
			"POST /api/profiles",
			"GET /api/profiles/{id}",
			"PATCH /api/profiles/{id}",
			"DELETE /api/profiles/{id}",
			"GET /api/archived-agents",
			"GET /api/profiles/{id}/work",
			"GET /api/profiles/{id}/stats",
			"GET /api/agent-setups/current",
			"POST /api/agent-setups",
			"GET /api/agent-setups/{id}",
			"POST /api/agent-setups/{id}/apply",
			"POST /api/agent-setups/{id}/discard",
		},
		reason: "Named Work agents were archived in migration 0118; writes are permanently refused and agents are configured in Agent mode instead.",
	},
	{
		feature: "Create the first-run sample tutorial project or mark release banners and browser push devices",
		group:   groupNoTool,
		routes: []string{
			"POST /api/projects/sample",
			"GET /api/updates/whats-new",
			"POST /api/updates/whats-new/seen",
			"GET /api/push",
			"POST /api/push/devices",
			"PATCH /api/push/devices/{id}",
			"DELETE /api/push/devices/{id}",
			"POST /api/push/devices/{id}/test",
			"GET /api/notifications/desktop",
		},
		reason: "First-run tutorial repository setup, browser ServiceWorker Web Push keys, desktop alert polling and release banner dismissal belong to the client UI.",
	},
	{
		feature: "Upload or download raw binary attachments, sandboxed artifact HTML and archive bundles",
		group:   groupNoTool,
		routes: []string{
			"POST /api/images",
			"GET /api/images/{id}",
			"GET /api/artifacts/{id}/raw",
			"GET /api/artifacts/{id}/revisions/{version}/raw",
			"GET /api/packs/export",
			"GET /api/admin/backups/{name}",
			"GET /api/admin/export",
			"GET /api/support/report",
			"GET /api/support/bundle",
		},
		reason: "Streams multipart binary files, sandboxed iframe assets or whole-instance archive downloads for the browser rather than structured Work state.",
	},
	{
		feature: "Internal turn MCP endpoint, runner tunnel, inbound webhook fire, SSE stream, probes and API reference",
		group:   groupNoTool,
		routes: []string{
			"POST /api/agent-turn/mcp",
			"GET /api/agent-turn/mcp",
			"GET /api/runner/connect",
			"POST /api/triggers/{id}/fire",
			"GET /api/events/stream",
			"GET /api/health",
			"GET /api/metrics",
			"GET /api/openapi.json",
			"GET /api/docs",
		},
		reason: "Machine-to-server transports, external webhook receivers, browser SSE streams, liveness/metrics probes and OpenAPI reference pages are protocol endpoints, not Work actions.",
	},
}
