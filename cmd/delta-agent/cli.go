package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

const maxCLIInputBytes = 1 << 20

const taskUsage = `usage:
  delta-agent task new [TITLE] --prompt TEXT|- [--hosts LIST] [--only-hosts LIST] [--cpus N] [--memory SIZE] [flags]
  delta-agent task list [--status LIST] [--agent KIND] [--profile ID] [--repo PATH] [-q TEXT] [--limit N] [--offset N] [--sort asc|desc] [--all] [flags]
  delta-agent task show <TASK_ID> [--messages [--limit N]] [flags]
  delta-agent task reply <TASK_ID> [TEXT|-] [--text TEXT] [--artifact ID]... [flags]
  delta-agent task approve <TASK_ID> --dialog ID (--option N | --selected 0,2 | --cancel) [--text TEXT] [flags]
  delta-agent task stop <TASK_ID> [flags]
  delta-agent task done <TASK_ID> [--force] [flags]

Common flags:
  --project ID|NAME|PATH  project scope (default: DELTA_AGENT_PROJECT_ID, else saved by 'delta-agent project use')
  --url URL               server base URL (default: DELTA_AGENT_URL, else [server] addr)
  --config PATH           configuration file
  --json                  print raw JSON output
`

const issueUsage = `usage:
  delta-agent issue new [TITLE] [--description TEXT|-] [--description-file PATH] [--status STATUS] [--priority P] [--label L]... [--assignee ID] [--parent ID] [--blocked-by ID]... [flags]
  delta-agent issue list [--status LIST] [--priority LIST] [--label LIST] [--assignee LIST] [--parent ID|none] [-q TEXT] [flags]

Common flags:
  --project ID|NAME|PATH  project scope (default: DELTA_AGENT_PROJECT_ID, else saved by 'delta-agent project use')
  --url URL               server base URL (default: DELTA_AGENT_URL, else [server] addr)
  --config PATH           configuration file
  --json                  print raw JSON output
`

const projectUsage = `usage:
  delta-agent project list [--archived] [--url URL] [--config PATH] [--json]
  delta-agent project use [ID|NAME|PATH | --clear] [--url URL] [--config PATH] [--json]
`

func runTask(args []string)    { os.Exit(defaultAPICLI().runTask(args)) }
func runIssue(args []string)   { os.Exit(defaultAPICLI().runIssue(args)) }
func runProject(args []string) { os.Exit(defaultAPICLI().runProject(args)) }

type commonFlags struct {
	config  string
	url     string
	project string
	json    bool
}

func (f *commonFlags) bind(fs *flag.FlagSet, withProject bool) {
	fs.StringVar(&f.config, "config", "", "configuration file")
	fs.StringVar(&f.url, "url", "", "server base URL (default: DELTA_AGENT_URL, else [server] addr)")
	if withProject {
		fs.StringVar(&f.project, "project", "", "project id, name or path")
	}
	fs.BoolVar(&f.json, "json", false, "print JSON output")
}

// csvListFlag accumulates repeated or comma-separated flag values.
type csvListFlag struct {
	values []string
	set    bool
	split  bool
}

func (s *csvListFlag) String() string { return strings.Join(s.values, ",") }

func (s *csvListFlag) Set(v string) error {
	s.set = true
	if !s.split {
		if v = strings.TrimSpace(v); v != "" {
			s.values = append(s.values, v)
		}
		return nil
	}
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			s.values = append(s.values, part)
		}
	}
	return nil
}

// boolState tracks whether a flag was explicitly set on the command line.
type isBoolFlagger interface {
	IsBoolFlag() bool
}

// parseInterspersedFlags allows flags before or after positional arguments
// (for example, `platform task show tsk_123 --json`) while still honouring `--`.
func parseInterspersedFlags(fs *flag.FlagSet, args []string) error {
	var flags, positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			positionals = append(positionals, arg)
			continue
		}
		namePart := strings.TrimLeft(arg, "-")
		if namePart == "" || len(arg)-len(namePart) > 2 {
			flags = append(flags, arg)
			continue
		}
		name, _, hasEq := strings.Cut(namePart, "=")
		flags = append(flags, arg)
		if hasEq {
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if bf, ok := f.Value.(isBoolFlagger); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	reordered := make([]string, 0, len(flags)+len(positionals))
	reordered = append(reordered, flags...)
	reordered = append(reordered, positionals...)
	return fs.Parse(reordered)
}

func visitedFlags(fs *flag.FlagSet) map[string]bool {
	seen := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	return seen
}

func (c apiCLI) newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.errOut)
	return fs
}

func (c apiCLI) readTextInput(inline, filePath string) (string, error) {
	if inline != "" && filePath != "" {
		return "", errors.New("pass only one of the inline text flag or file flag")
	}
	var r io.Reader
	var closeFn func()
	switch {
	case filePath != "":
		f, err := os.Open(filePath)
		if err != nil {
			return "", err
		}
		r = f
		closeFn = func() { _ = f.Close() }
	case inline == "-":
		r = c.in
		if r == nil {
			return "", errors.New("stdin is not available")
		}
	default:
		return inline, nil
	}
	if closeFn != nil {
		defer closeFn()
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxCLIInputBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxCLIInputBytes {
		return "", fmt.Errorf("input exceeds %d KiB", maxCLIInputBytes>>10)
	}
	return string(raw), nil
}

func (c apiCLI) writeJSON(v any) error {
	enc := json.NewEncoder(c.out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (c apiCLI) failf(prefix string, err error) int {
	fmt.Fprintf(c.errOut, "%s: %v\n", prefix, err)
	return 1
}

func (c apiCLI) prepareClient(cf commonFlags, ignoreSavedProject bool) (apiConn, context.Context, context.CancelFunc, error) {
	conn, err := c.connect(cf.config, cf.url, cf.project, ignoreSavedProject)
	if err != nil {
		return apiConn{}, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), apiRequestTimeout)
	if conn.projectRef != "" {
		id, err := conn.client.resolveProjectRef(ctx, conn.projectRef)
		if err != nil {
			cancel()
			return apiConn{}, nil, nil, err
		}
		conn.client.project = id
	}
	return conn, ctx, cancel, nil
}

// --- platform task -----------------------------------------------------------

func (c apiCLI) runTask(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(c.errOut, taskUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "new":
		return c.taskNew(rest)
	case "list":
		return c.taskList(rest)
	case "show":
		return c.taskShow(rest)
	case "reply":
		return c.taskReply(rest)
	case "approve":
		return c.taskApprove(rest)
	case "stop":
		return c.taskStop(rest)
	case "done":
		return c.taskDone(rest)
	default:
		fmt.Fprintf(c.errOut, "task: unknown subcommand %q\n%s", verb, taskUsage)
		return 2
	}
}

func (c apiCLI) taskNew(args []string) int {
	fs := c.newFlagSet("task new")
	var cf commonFlags
	cf.bind(fs, true)
	title := fs.String("title", "", "task title (or pass as first argument)")
	prompt := fs.String("prompt", "", "task brief (use - to read from stdin)")
	promptFile := fs.String("prompt-file", "", "read task brief from file")
	repo := fs.String("repo", "", "repository path (default: project's working directory)")
	agent := fs.String("agent", "", "agent kind (e.g. claude, codex, opencode, agy)")
	agentModel := fs.String("model", "", "model id, or a family for its newest version (claude-opus,newest)")
	effort := fs.String("effort", "", "reasoning effort / variant")
	account := fs.String("account", "", "Claude account id")
	perm := fs.String("permission", "", "permission mode: cli|read_only|ask|edit|sandbox|full")
	profile := fs.String("profile", "", "refused: named agents were archived")
	tmpl := fs.String("template", "", "template id")
	issue := fs.String("issue", "", "issue id or identifier")
	parent := fs.String("parent", "", "parent task id")
	dependsOn := fs.String("depends-on", "", "task id that must finish first")
	rubric := fs.String("rubric", "", "rubric id")
	worktree := fs.Bool("worktree", false, "run in a git worktree")
	noWorktree := fs.Bool("no-worktree", false, "run directly in the working directory")
	autostart := fs.Bool("autostart", false, "admit the task to the queue automatically")
	noAutostart := fs.Bool("no-autostart", false, "keep the task queued until started manually")
	var artifacts csvListFlag
	artifacts.split = true
	fs.Var(&artifacts, "artifact", "referenced artifact id (repeatable or comma-separated)")
	hosts, onlyHosts := csvListFlag{split: true}, csvListFlag{split: true}
	fs.Var(&hosts, "hosts", "sandbox: hosts on top of the project's (repeatable or comma-separated)")
	fs.Var(&onlyHosts, "only-hosts", "sandbox: no more than these of all the hosts (repeatable or comma-separated; \"\" is none)")
	cpus := fs.String("cpus", "", "sandbox: number of CPUs, such as 2 or 1.5")
	memory := fs.String("memory", "", "sandbox: memory, such as 4G or 512M")

	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if *worktree && *noWorktree {
		fmt.Fprintln(c.errOut, "task new: pass at most one of --worktree or --no-worktree")
		return 2
	}
	if *autostart && *noAutostart {
		fmt.Fprintln(c.errOut, "task new: pass at most one of --autostart or --no-autostart")
		return 2
	}
	if fs.NArg() > 1 || (fs.NArg() == 1 && *title != "") {
		fmt.Fprintln(c.errOut, "task new: pass the title once (either as the first argument or with --title)")
		return 2
	}
	resolvedTitle := strings.TrimSpace(*title)
	if fs.NArg() == 1 {
		resolvedTitle = strings.TrimSpace(fs.Arg(0))
	}
	if resolvedTitle == "" {
		fmt.Fprintln(c.errOut, "task new: title is required")
		return 2
	}
	promptText, err := c.readTextInput(*prompt, *promptFile)
	if err != nil {
		return c.failf("task new", err)
	}
	if strings.TrimSpace(promptText) == "" {
		fmt.Fprintln(c.errOut, "task new: prompt is required (--prompt TEXT|- or --prompt-file PATH)")
		return 2
	}

	seen := visitedFlags(fs)
	in := orchestrator.CreateTaskInput{
		Title:       resolvedTitle,
		Prompt:      promptText,
		RepoPath:    strings.TrimSpace(*repo),
		AgentKind:   strings.TrimSpace(*agent),
		TemplateID:  strings.TrimSpace(*tmpl),
		ProfileID:   strings.TrimSpace(*profile),
		RubricID:    strings.TrimSpace(*rubric),
		ParentID:    strings.TrimSpace(*parent),
		DependsOn:   strings.TrimSpace(*dependsOn),
		IssueID:     strings.TrimSpace(*issue),
		ArtifactIDs: artifacts.values,
	}
	if seen["model"] {
		in.AgentModel = agentModel
	}
	if seen["effort"] {
		in.AgentEffort = effort
	}
	if seen["account"] {
		in.AgentAccount = account
	}
	if seen["permission"] {
		in.PermissionMode = perm
	}
	if hosts.set || onlyHosts.set || seen["cpus"] || seen["memory"] {
		// An empty list is one without hosts, not one left out.
		list := func(f csvListFlag) *[]string {
			if !f.set {
				return nil
			}
			values := append([]string{}, f.values...)
			return &values
		}
		in.Sandbox = &orchestrator.SandboxInput{Hosts: list(hosts), OnlyHosts: list(onlyHosts)}
		if seen["cpus"] {
			in.Sandbox.CPUs = cpus
		}
		if seen["memory"] {
			in.Sandbox.Memory = memory
		}
	}
	if *worktree {
		t := true
		in.Worktree = &t
	} else if *noWorktree {
		f := false
		in.Worktree = &f
	}
	if *autostart {
		t := true
		in.Autostart = &t
	} else if *noAutostart {
		f := false
		in.Autostart = &f
	}

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("task new", err)
	}
	defer cancel()
	in.ProjectID = conn.client.project

	var task model.TaskView
	if err := conn.client.do(ctx, http.MethodPost, "/api/tasks", in, &task); err != nil {
		return c.failf("task new", err)
	}
	if cf.json {
		if err := c.writeJSON(task); err != nil {
			return c.failf("task new", err)
		}
		return 0
	}
	printTaskSummaryLine(c.out, task)
	return 0
}

func (c apiCLI) taskList(args []string) int {
	fs := c.newFlagSet("task list")
	var cf commonFlags
	cf.bind(fs, true)
	var statuses csvListFlag
	statuses.split = true
	fs.Var(&statuses, "status", "filter by status (comma-separated or repeatable)")
	agent := fs.String("agent", "", "filter by agent kind")
	profile := fs.String("profile", "", "filter by the archived named agent a task ran as")
	repo := fs.String("repo", "", "filter by repository path")
	query := fs.String("q", "", "search text")
	fs.StringVar(query, "query", "", "search text")
	limit := fs.Int("limit", 0, "maximum tasks to return (1-500)")
	offset := fs.Int("offset", 0, "result offset")
	sortOrder := fs.String("sort", "", "sort order: asc|desc")
	all := fs.Bool("all", false, "ignore DELTA_AGENT_PROJECT_ID and saved project")

	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(c.errOut, "task list: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *all && strings.TrimSpace(cf.project) != "" {
		fmt.Fprintln(c.errOut, "task list: pass either --all or --project, not both")
		return 2
	}

	q := url.Values{}
	if len(statuses.values) > 0 {
		q.Set("status", strings.Join(statuses.values, ","))
	}
	if *agent != "" {
		q.Set("agent_kind", *agent)
	}
	if *profile != "" {
		q.Set("profile_id", *profile)
	}
	if *repo != "" {
		q.Set("repo", *repo)
	}
	if *query != "" {
		q.Set("q", *query)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	if *offset > 0 {
		q.Set("offset", strconv.Itoa(*offset))
	}
	if *sortOrder != "" {
		q.Set("sort", *sortOrder)
	}
	path := "/api/tasks"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}

	conn, ctx, cancel, err := c.prepareClient(cf, *all)
	if err != nil {
		return c.failf("task list", err)
	}
	defer cancel()

	var resp struct {
		Tasks []model.TaskSummary `json:"tasks"`
	}
	if err := conn.client.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return c.failf("task list", err)
	}
	if cf.json {
		if err := c.writeJSON(resp); err != nil {
			return c.failf("task list", err)
		}
		return 0
	}
	if len(resp.Tasks) == 0 {
		fmt.Fprintln(c.out, "No tasks.")
		return 0
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tAGENT\tTITLE")
	for _, t := range resp.Tasks {
		status := string(t.Status)
		if t.QueueHold != nil {
			status += " (held: " + t.QueueHold.Reason + ")"
		}
		title := t.Title
		if t.Issue != nil && t.Issue.Identifier != "" {
			title = t.Issue.Identifier + " " + title
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.ID, status, t.AgentKind, title)
	}
	_ = tw.Flush()
	return 0
}

func (c apiCLI) taskShow(args []string) int {
	fs := c.newFlagSet("task show")
	var cf commonFlags
	cf.bind(fs, true)
	withMessages := fs.Bool("messages", false, "also fetch recent conversation messages")
	limit := fs.Int("limit", 50, "maximum messages to include with --messages")

	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(c.errOut, "task show: expected <TASK_ID>")
		return 2
	}
	id := strings.TrimSpace(fs.Arg(0))

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("task show", err)
	}
	defer cancel()

	var task model.TaskView
	if err := conn.client.do(ctx, http.MethodGet, "/api/tasks/"+url.PathEscape(id), nil, &task); err != nil {
		return c.failf("task show", err)
	}
	var conv *struct {
		Messages []model.Message `json:"messages"`
		Cursor   int64           `json:"cursor"`
	}
	if *withMessages {
		path := fmt.Sprintf("/api/tasks/%s/conversation?limit=%d", url.PathEscape(id), max(*limit, 1))
		conv = &struct {
			Messages []model.Message `json:"messages"`
			Cursor   int64           `json:"cursor"`
		}{}
		if err := conn.client.do(ctx, http.MethodGet, path, nil, conv); err != nil {
			return c.failf("task show", err)
		}
	}
	if cf.json {
		var out any = task
		if conv != nil {
			out = map[string]any{"task": task, "messages": conv.Messages, "cursor": conv.Cursor}
		}
		if err := c.writeJSON(out); err != nil {
			return c.failf("task show", err)
		}
		return 0
	}
	printTaskDetail(c.out, task)
	if conv != nil && len(conv.Messages) > 0 {
		fmt.Fprintln(c.out, "\nMessages:")
		for _, m := range conv.Messages {
			text := strings.TrimSpace(m.Content)
			if text == "" {
				continue
			}
			fmt.Fprintf(c.out, "  [%s] %s\n", m.Role, text)
		}
	}
	return 0
}

func (c apiCLI) taskReply(args []string) int {
	fs := c.newFlagSet("task reply")
	var cf commonFlags
	cf.bind(fs, true)
	textFlag := fs.String("text", "", "message text (use - to read from stdin)")
	var artifacts csvListFlag
	artifacts.split = true
	fs.Var(&artifacts, "artifact", "referenced artifact id (repeatable or comma-separated)")

	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(c.errOut, "task reply: expected <TASK_ID> [TEXT|-]")
		return 2
	}
	id := strings.TrimSpace(fs.Arg(0))
	if *textFlag != "" && fs.NArg() > 1 {
		fmt.Fprintln(c.errOut, "task reply: pass the message either as arguments or with --text, not both")
		return 2
	}
	raw := *textFlag
	if raw == "" && fs.NArg() > 1 {
		raw = strings.Join(fs.Args()[1:], " ")
	}
	text, err := c.readTextInput(raw, "")
	if err != nil {
		return c.failf("task reply", err)
	}
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(c.errOut, "task reply: message text is required")
		return 2
	}

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("task reply", err)
	}
	defer cancel()

	body := map[string]any{"text": text}
	if len(artifacts.values) > 0 {
		body["artifact_ids"] = artifacts.values
	}
	var task model.TaskView
	if err := conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/messages", body, &task); err != nil {
		return c.failf("task reply", err)
	}
	if cf.json {
		if err := c.writeJSON(task); err != nil {
			return c.failf("task reply", err)
		}
		return 0
	}
	printTaskSummaryLine(c.out, task)
	return 0
}

func (c apiCLI) taskApprove(args []string) int {
	fs := c.newFlagSet("task approve")
	var cf commonFlags
	cf.bind(fs, true)
	dialogID := fs.String("dialog", "", "dialog id from 'delta-agent task show <id>' (required)")
	option := fs.Int("option", 0, "0-based option index for a single-choice dialog")
	selected := fs.String("selected", "", "comma-separated 0-based option indexes for a multi-select dialog")
	text := fs.String("text", "", "free text for an input option")
	cancelDlg := fs.Bool("cancel", false, "dismiss the dialog with Esc")

	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(c.errOut, "task approve: expected <TASK_ID>")
		return 2
	}
	id := strings.TrimSpace(fs.Arg(0))
	if strings.TrimSpace(*dialogID) == "" {
		fmt.Fprintf(c.errOut, "task approve: --dialog is required (run 'delta-agent task show %s' to see the current dialog and its id)\n", id)
		return 2
	}
	seen := visitedFlags(fs)
	answer := orchestrator.DialogAnswer{
		DialogID: strings.TrimSpace(*dialogID),
		Text:     *text,
		Cancel:   *cancelDlg,
	}
	choices := 0
	if seen["option"] {
		opt := *option
		answer.Option = &opt
		choices++
	}
	if seen["selected"] {
		sel, err := parseIndexList(*selected)
		if err != nil {
			fmt.Fprintf(c.errOut, "task approve: --selected: %v\n", err)
			return 2
		}
		answer.Selected = sel
		choices++
	}
	if *cancelDlg {
		choices++
	}
	if choices != 1 {
		fmt.Fprintln(c.errOut, "task approve: pass exactly one of --option, --selected or --cancel")
		return 2
	}

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("task approve", err)
	}
	defer cancel()

	var task model.TaskView
	if err := conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/answer", dialogAnswerBody(answer), &task); err != nil {
		return c.failf("task approve", err)
	}
	if cf.json {
		if err := c.writeJSON(task); err != nil {
			return c.failf("task approve", err)
		}
		return 0
	}
	printTaskSummaryLine(c.out, task)
	return 0
}

func (c apiCLI) taskStop(args []string) int {
	fs := c.newFlagSet("task stop")
	var cf commonFlags
	cf.bind(fs, true)
	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(c.errOut, "task stop: expected <TASK_ID>")
		return 2
	}
	id := strings.TrimSpace(fs.Arg(0))

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("task stop", err)
	}
	defer cancel()

	var task model.TaskView
	if err := conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/stop", nil, &task); err != nil {
		return c.failf("task stop", err)
	}
	if cf.json {
		if err := c.writeJSON(task); err != nil {
			return c.failf("task stop", err)
		}
		return 0
	}
	printTaskSummaryLine(c.out, task)
	return 0
}

func (c apiCLI) taskDone(args []string) int {
	fs := c.newFlagSet("task done")
	var cf commonFlags
	cf.bind(fs, true)
	force := fs.Bool("force", false, "override incomplete rubric checks (recorded on the task)")
	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(c.errOut, "task done: expected <TASK_ID>")
		return 2
	}
	id := strings.TrimSpace(fs.Arg(0))

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("task done", err)
	}
	defer cancel()

	var body any
	if *force {
		body = orchestrator.MarkDoneOptions{Force: true}
	}
	var task model.TaskView
	if err := conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/done", body, &task); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == "rubric_incomplete" {
			fmt.Fprintf(c.errOut, "task done: %v (confirm the rubric checks first, or pass --force to record an override)\n", err)
			return 1
		}
		return c.failf("task done", err)
	}
	if cf.json {
		if err := c.writeJSON(task); err != nil {
			return c.failf("task done", err)
		}
		return 0
	}
	printTaskSummaryLine(c.out, task)
	return 0
}

// --- platform issue ----------------------------------------------------------

func (c apiCLI) runIssue(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(c.errOut, issueUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "new":
		return c.issueNew(rest)
	case "list":
		return c.issueList(rest)
	default:
		fmt.Fprintf(c.errOut, "issue: unknown subcommand %q\n%s", verb, issueUsage)
		return 2
	}
}

func (c apiCLI) issueNew(args []string) int {
	fs := c.newFlagSet("issue new")
	var cf commonFlags
	cf.bind(fs, true)
	title := fs.String("title", "", "issue title (or pass as first argument)")
	desc := fs.String("description", "", "issue description (use - to read from stdin)")
	descFile := fs.String("description-file", "", "read issue description from file")
	status := fs.String("status", "", "initial status: triage|deferred|backlog|todo|in_progress|in_review|done|cancelled")
	priority := fs.String("priority", "", "priority: 0-4 or none|urgent|high|medium|low")
	assignee := fs.String("assignee", "", "assignee: me or user id")
	parent := fs.String("parent", "", "parent issue id or identifier")
	var labels, blockedBy csvListFlag
	labels.split = true
	blockedBy.split = true
	fs.Var(&labels, "label", "label (repeatable or comma-separated)")
	fs.Var(&blockedBy, "blocked-by", "blocking issue id or identifier (repeatable or comma-separated)")

	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 1 || (fs.NArg() == 1 && *title != "") {
		fmt.Fprintln(c.errOut, "issue new: pass the title once (either as the first argument or with --title)")
		return 2
	}
	resolvedTitle := strings.TrimSpace(*title)
	if fs.NArg() == 1 {
		resolvedTitle = strings.TrimSpace(fs.Arg(0))
	}
	if resolvedTitle == "" {
		fmt.Fprintln(c.errOut, "issue new: title is required")
		return 2
	}
	descText, err := c.readTextInput(*desc, *descFile)
	if err != nil {
		return c.failf("issue new", err)
	}

	seen := visitedFlags(fs)
	payload := issueCreatePayload{Title: resolvedTitle}
	if seen["description"] || seen["description-file"] {
		payload.Description = &descText
	}
	if seen["status"] {
		st := model.IssueStatus(strings.TrimSpace(*status))
		payload.Status = &st
	}
	if seen["priority"] {
		p, err := parsePriority(*priority)
		if err != nil {
			fmt.Fprintf(c.errOut, "issue new: --priority: %v\n", err)
			return 2
		}
		payload.Priority = &p
	}
	if labels.set {
		v := labels.values
		payload.Labels = &v
	}
	if seen["assignee"] {
		a := strings.TrimSpace(*assignee)
		payload.Assignee = &a
	}
	if seen["parent"] {
		p := strings.TrimSpace(*parent)
		payload.ParentID = &p
	}
	if blockedBy.set {
		v := blockedBy.values
		payload.BlockedBy = &v
	}

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("issue new", err)
	}
	defer cancel()
	payload.ProjectID = conn.client.project
	if conn.isRunToken {
		if taskID := strings.TrimSpace(conn.getenv("DELTA_AGENT_TASK_ID")); taskID != "" {
			payload.SourceTaskID = taskID
		}
	}

	var iss model.IssueDetail
	if err := conn.client.do(ctx, http.MethodPost, "/api/issues", payload, &iss); err != nil {
		return c.failf("issue new", err)
	}
	if cf.json {
		if err := c.writeJSON(iss); err != nil {
			return c.failf("issue new", err)
		}
		return 0
	}
	fmt.Fprintf(c.out, "%s  [%s]  %s\n", iss.Identifier, iss.Status, iss.Title)
	return 0
}

func (c apiCLI) issueList(args []string) int {
	fs := c.newFlagSet("issue list")
	var cf commonFlags
	cf.bind(fs, true)
	var statuses, priorities, labels, assignees csvListFlag
	statuses.split, priorities.split, labels.split, assignees.split = true, true, true, true
	fs.Var(&statuses, "status", "filter by status (comma-separated or repeatable)")
	fs.Var(&priorities, "priority", "filter by priority: 0-4 or none|urgent|high|medium|low")
	fs.Var(&labels, "label", "filter by label (comma-separated or repeatable)")
	fs.Var(&assignees, "assignee", "filter by assignee (comma-separated or repeatable)")
	parent := fs.String("parent", "", "parent issue id/identifier, or 'none' for top-level")
	query := fs.String("q", "", "search text")
	fs.StringVar(query, "query", "", "search text")

	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(c.errOut, "issue list: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	q := url.Values{}
	if len(statuses.values) > 0 {
		q.Set("status", strings.Join(statuses.values, ","))
	}
	if len(priorities.values) > 0 {
		norm := make([]string, 0, len(priorities.values))
		for _, p := range priorities.values {
			n, err := parsePriority(p)
			if err != nil {
				fmt.Fprintf(c.errOut, "issue list: --priority: %v\n", err)
				return 2
			}
			norm = append(norm, strconv.Itoa(n))
		}
		q.Set("priority", strings.Join(norm, ","))
	}
	if len(labels.values) > 0 {
		q.Set("label", strings.Join(labels.values, ","))
	}
	if len(assignees.values) > 0 {
		q.Set("assignee", strings.Join(assignees.values, ","))
	}
	if *parent != "" {
		q.Set("parent_id", *parent)
	}
	if *query != "" {
		q.Set("q", *query)
	}
	path := "/api/issues"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}

	conn, ctx, cancel, err := c.prepareClient(cf, false)
	if err != nil {
		return c.failf("issue list", err)
	}
	defer cancel()

	var resp orchestrator.IssueList
	if err := conn.client.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return c.failf("issue list", err)
	}
	if cf.json {
		if err := c.writeJSON(resp); err != nil {
			return c.failf("issue list", err)
		}
		return 0
	}
	if len(resp.Issues) == 0 {
		fmt.Fprintln(c.out, "No issues.")
		return 0
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tPRI\tTITLE\tLABELS")
	for _, iss := range resp.Issues {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			iss.Identifier, iss.Status, priorityWord(iss.Priority), iss.Title, strings.Join(iss.Labels, ","))
	}
	_ = tw.Flush()
	return 0
}

// --- platform project --------------------------------------------------------

func (c apiCLI) runProject(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(c.errOut, projectUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "list":
		return c.projectList(rest)
	case "use":
		return c.projectUse(rest)
	default:
		fmt.Fprintf(c.errOut, "project: unknown subcommand %q\n%s", verb, projectUsage)
		return 2
	}
}

func (c apiCLI) projectList(args []string) int {
	fs := c.newFlagSet("project list")
	var cf commonFlags
	cf.bind(fs, false)
	archived := fs.Bool("archived", false, "include archived projects")
	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(c.errOut, "project list: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	conn, err := c.connect(cf.config, cf.url, "", false)
	if err != nil {
		return c.failf("project list", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), apiRequestTimeout)
	defer cancel()

	path := "/api/projects"
	if *archived {
		path += "?include_archived=1"
	}
	var resp struct {
		Projects []model.Project `json:"projects"`
	}
	if err := conn.client.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return c.failf("project list", err)
	}
	if cf.json {
		if err := c.writeJSON(resp); err != nil {
			return c.failf("project list", err)
		}
		return 0
	}
	if len(resp.Projects) == 0 {
		fmt.Fprintln(c.out, "No projects.")
		return 0
	}
	active := conn.projectRef
	if active != "" && !strings.HasPrefix(active, "prj_") {
		if id, err := matchProject(resp.Projects, active); err == nil {
			active = id
		}
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, " \tID\tNAME\tPATH")
	for _, p := range resp.Projects {
		mark := " "
		if active != "" && p.ID == active {
			mark = "*"
		}
		name := p.Name
		if p.Archived {
			name += " (archived)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", mark, p.ID, name, p.Path)
	}
	_ = tw.Flush()
	return 0
}

func (c apiCLI) projectUse(args []string) int {
	fs := c.newFlagSet("project use")
	var cf commonFlags
	cf.bind(fs, false)
	clear := fs.Bool("clear", false, "clear the saved project for this server")
	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if *clear && fs.NArg() > 0 {
		fmt.Fprintln(c.errOut, "project use: pass either a project or --clear, not both")
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(c.errOut, "project use: expected at most one <ID|NAME|PATH>")
		return 2
	}

	conn, err := c.connect(cf.config, cf.url, "", false)
	if err != nil {
		return c.failf("project use", err)
	}
	if *clear {
		if conn.state.ByServer != nil {
			delete(conn.state.ByServer, conn.client.base)
		}
		if err := saveCLIState(conn.stateFile, conn.state); err != nil {
			return c.failf("project use", err)
		}
		if cf.json {
			if err := c.writeJSON(map[string]any{"project_id": "", "server": conn.client.base}); err != nil {
				return c.failf("project use", err)
			}
			return 0
		}
		fmt.Fprintf(c.out, "Cleared default project for %s.\n", conn.client.base)
		return 0
	}
	if fs.NArg() == 0 {
		if cf.json {
			if err := c.writeJSON(map[string]any{
				"project_id": conn.projectRef,
				"source":     conn.projectSource,
				"server":     conn.client.base,
			}); err != nil {
				return c.failf("project use", err)
			}
			return 0
		}
		if conn.projectRef == "" {
			fmt.Fprintf(c.out, "No default project selected for %s.\n", conn.client.base)
			return 0
		}
		src := conn.projectSource
		if src == "env" {
			src = "DELTA_AGENT_PROJECT_ID"
		}
		fmt.Fprintf(c.out, "%s (%s, %s)\n", conn.projectRef, conn.client.base, src)
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), apiRequestTimeout)
	defer cancel()
	project, err := conn.client.resolveProjectDetail(ctx, fs.Arg(0))
	if err != nil {
		return c.failf("project use", err)
	}
	if conn.state.ByServer == nil {
		conn.state.ByServer = make(map[string]string)
	}
	conn.state.ByServer[conn.client.base] = project.ID
	if err := saveCLIState(conn.stateFile, conn.state); err != nil {
		return c.failf("project use", err)
	}
	if cf.json {
		if err := c.writeJSON(map[string]any{"project": project, "server": conn.client.base}); err != nil {
			return c.failf("project use", err)
		}
		return 0
	}
	fmt.Fprintf(c.out, "Using project %s (%s) for %s.\n", project.Name, project.ID, conn.client.base)
	return 0
}

// --- formatting & parsing helpers --------------------------------------------

func printTaskSummaryLine(w io.Writer, t model.TaskView) {
	line := fmt.Sprintf("%s  [%s]  %s", t.ID, t.Status, t.Title)
	if t.AgentKind != "" {
		line += fmt.Sprintf(" (%s)", t.AgentKind)
	}
	fmt.Fprintln(w, line)
	if t.Error != "" {
		fmt.Fprintf(w, "  error: %s\n", t.Error)
	}
	if t.Warning != "" {
		fmt.Fprintf(w, "  warning: %s\n", t.Warning)
	}
}

func printTaskDetail(w io.Writer, t model.TaskView) {
	fmt.Fprintf(w, "%s  [%s]  %s\n", t.ID, t.Status, t.Title)
	if t.ProjectID != "" {
		fmt.Fprintf(w, "  project:    %s\n", t.ProjectID)
	}
	if t.RepoPath != "" {
		fmt.Fprintf(w, "  repo:       %s\n", t.RepoPath)
	}
	if t.Run != nil && t.Run.Branch != "" {
		fmt.Fprintf(w, "  branch:     %s\n", t.Run.Branch)
	}
	agentLine := t.AgentKind
	if t.AgentModel != "" {
		agentLine += " · " + modelcatalog.ChoiceLabel(t.AgentModel)
		if t.Run != nil && t.Run.AgentModelChoice != "" && t.Run.AgentModel != "" {
			// The version its current run started with.
			agentLine += " = " + t.Run.AgentModel
		}
	}
	if t.AgentEffort != "" {
		agentLine += " · " + t.AgentEffort
	}
	if t.PermissionMode != "" {
		agentLine += " · " + string(t.PermissionMode)
	}
	if agentLine != "" {
		fmt.Fprintf(w, "  agent:      %s\n", agentLine)
	}
	if t.Issue != nil && t.Issue.Identifier != "" {
		fmt.Fprintf(w, "  issue:      %s %s\n", t.Issue.Identifier, t.Issue.Title)
	}
	if t.QueueHold != nil {
		msg := t.QueueHold.Reason
		if t.QueueHold.Message != "" {
			msg += ": " + t.QueueHold.Message
		}
		fmt.Fprintf(w, "  hold:       %s\n", msg)
	}
	if t.Warning != "" {
		fmt.Fprintf(w, "  warning:    %s\n", t.Warning)
	}
	if t.Error != "" {
		fmt.Fprintf(w, "  error:      %s\n", t.Error)
	}
	if t.PendingSecretRequests > 0 {
		fmt.Fprintf(w, "  secrets:    %d pending consent request%s\n", t.PendingSecretRequests, plural(t.PendingSecretRequests))
	}
	if n := t.PendingSandboxQuestions; n > 0 {
		fmt.Fprintf(w, "  sandbox:    %d question%s waiting for a person\n", n, plural(n))
	}
	if t.Dialog != nil {
		fmt.Fprintf(w, "\nDialog (%s):\n", t.Dialog.ID)
		if t.Dialog.Title != "" {
			fmt.Fprintf(w, "  %s\n", t.Dialog.Title)
		}
		if t.Dialog.Question != "" {
			fmt.Fprintf(w, "  %s\n", t.Dialog.Question)
		}
		if t.Dialog.Context != "" {
			fmt.Fprintf(w, "  %s\n", t.Dialog.Context)
		}
		for _, opt := range t.Dialog.Options {
			var tags []string
			if opt.Hotkey != "" {
				tags = append(tags, "key:"+opt.Hotkey)
			}
			if opt.Checked != nil {
				if *opt.Checked {
					tags = append(tags, "checked")
				} else {
					tags = append(tags, "unchecked")
				}
			}
			if opt.Input {
				tags = append(tags, "input")
			}
			suffix := ""
			if len(tags) > 0 {
				suffix = " (" + strings.Join(tags, ", ") + ")"
			}
			fmt.Fprintf(w, "  [%d] %s%s\n", opt.Index, opt.Label, suffix)
			if opt.Detail != "" {
				fmt.Fprintf(w, "      %s\n", opt.Detail)
			}
		}
		if t.Dialog.Multi {
			fmt.Fprintf(w, "  Answer: delta-agent task approve %s --dialog %s --selected 0,1\n", t.ID, t.Dialog.ID)
		} else {
			fmt.Fprintf(w, "  Answer: delta-agent task approve %s --dialog %s --option 0\n", t.ID, t.Dialog.ID)
		}
		if t.Dialog.Cancelable {
			fmt.Fprintf(w, "  Cancel: delta-agent task approve %s --dialog %s --cancel\n", t.ID, t.Dialog.ID)
		}
	}
	if len(t.Rubric) > 0 {
		fmt.Fprintln(w, "\nRubric:")
		for i, crit := range t.Rubric {
			state := "open"
			if i < len(t.RubricChecks) && t.RubricChecks[i].State != "" {
				state = string(t.RubricChecks[i].State)
			}
			fmt.Fprintf(w, "  [%s] %s\n", state, crit)
		}
	}
	if len(t.Checks) > 0 {
		fmt.Fprintln(w, "\nChecks:")
		for _, ch := range t.Checks {
			fmt.Fprintf(w, "  [%s] %s\n", ch.Status, ch.Name)
		}
	}
	if len(t.Subtasks) > 0 {
		fmt.Fprintln(w, "\nSubtasks:")
		for _, s := range t.Subtasks {
			fmt.Fprintf(w, "  %s  [%s]  %s (%s)\n", s.ID, s.Status, s.Title, s.Key)
		}
	}
	if strings.TrimSpace(t.Prompt) != "" {
		fmt.Fprintf(w, "\nBrief:\n%s\n", strings.TrimRight(t.Prompt, "\n"))
	}
}

func parseIndexList(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []int{}, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid option index %q (expected non-negative integers)", p)
		}
		out = append(out, n)
	}
	return out, nil
}

func parsePriority(raw string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "none":
		return model.PriorityNone, nil
	case "1", "urgent":
		return model.PriorityUrgent, nil
	case "2", "high":
		return model.PriorityHigh, nil
	case "3", "medium":
		return model.PriorityMedium, nil
	case "4", "low":
		return model.PriorityLow, nil
	default:
		return 0, fmt.Errorf("unknown priority %q (expected 0-4 or none|urgent|high|medium|low)", raw)
	}
}

func priorityWord(p int) string {
	switch p {
	case model.PriorityUrgent:
		return "urgent"
	case model.PriorityHigh:
		return "high"
	case model.PriorityMedium:
		return "medium"
	case model.PriorityLow:
		return "low"
	default:
		return "none"
	}
}
