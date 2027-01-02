package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The connections of a sandboxed run. An MCP server stays behind Delta Agent
// (tool_gateway.go): the agent's configuration names the run's gateway and the
// variable with its run token, and no credential. An API connection is its
// credential, so the agent gets that in its shell, by the connection's setting
// in the project and the mode: what the mode asks about is asked once per task,
// and a yes opens the connection's own host too. A sign-in for a Git host is
// never handed out: Delta Agent pushes for the task (sandbox_push.go).

// gitEnvPrefixes start the variables that hold a Git host's token.
var gitEnvPrefixes = []string{"GH_", "GITHUB_", "GITLAB_", "GL_", "GITEA_", "FORGEJO_", "BITBUCKET_", "CODEBERG_", "GIT_", "AZURE_DEVOPS_"}

// gitTokenPrefixes start the tokens themselves, whatever their variable is
// called.
var gitTokenPrefixes = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "ATBB"}

// gitHosts are Git hosts everybody knows, with the hosts of their APIs.
var gitHosts = []string{"github.com", "githubcopilot.com", "gitlab.com", "bitbucket.org", "codeberg.org", "gitea.com", "dev.azure.com", "visualstudio.com"}

// gitSignIn reports whether an API connection holds a sign-in for a Git host.
// remotes are the hosts of the project's repository.
func gitSignIn(c model.Connection, remotes []string) bool {
	if _, ok := gitCredential(c); ok {
		return true
	}
	for name, v := range c.Env {
		for _, prefix := range gitEnvPrefixes {
			if strings.HasPrefix(strings.ToUpper(name), prefix) {
				return true
			}
		}
		for _, prefix := range gitTokenPrefixes {
			if strings.HasPrefix(strings.TrimSpace(v), prefix) {
				return true
			}
		}
	}
	host, _, ok := connectionDestination(c)
	if !ok {
		return false
	}
	return slices.Contains(remotes, host) || slices.ContainsFunc(gitHosts, func(h string) bool {
		return host == h || strings.HasSuffix(host, "."+h)
	})
}

// Why a sandboxed task does not get a connection, as its agent and its timeline
// read it. The panel words them itself, by unavailableCode.
const (
	whyGitSignIn     = "it holds a sign-in for a Git host, which a sandboxed task never gets; Delta Agent pushes its branch for it"
	whyBrowserSignIn = "the agent's CLI signs in to it through the browser, which a sandboxed task cannot do; set it up with a token instead"
)

// unavailableCode names a reason of sandboxUnavailable for the panel.
func unavailableCode(why string) string {
	switch why {
	case whyGitSignIn:
		return "git_sign_in"
	case whyBrowserSignIn:
		return "browser_sign_in"
	case whyNoToolLimit:
		return "no_memory_limit"
	}
	return ""
}

// sandboxUnavailable says why no sandboxed task of a project gets a connection,
// "" when they do.
func (o *Orchestrator) sandboxUnavailable(ctx context.Context, projectID string, c model.Connection) string {
	if c.Kind == model.ConnectionAPI {
		if gitSignIn(c, o.projectGitHosts(ctx, projectID)) {
			return whyGitSignIn
		}
		return ""
	}
	if c.Transport == model.TransportStdio {
		if o.containerEnabled() {
			return ""
		}
		if _, _, err := o.toolBound(ctx); err != nil {
			return err.Error()
		}
		return ""
	}
	if len(c.HeaderKeys) > 0 || c.Template == "" {
		return ""
	}
	tpl, ok := o.findConnectionTemplate(c.Template)
	if !ok {
		return ""
	}
	for _, m := range tpl.Methods {
		if m.SignIn && m.Transport == c.Transport && m.URL == c.URL {
			return whyBrowserSignIn
		}
	}
	return ""
}

// projectGitHosts are the hosts of the project's repository.
func (o *Orchestrator) projectGitHosts(ctx context.Context, projectID string) []string {
	if projectID == "" {
		return nil
	}
	p, err := o.st.GetProject(ctx, projectID)
	if err != nil || p.Path == "" {
		return nil
	}
	return worktree.RemoteHostNames(ctx, p.Path)
}

// loadsThroughGateway says why an agent does not load MCP servers from its
// run's gateway, "" when it does.
func (o *Orchestrator) loadsThroughGateway(kind string, r *model.SandboxRecipe) string {
	if _, custom := o.conf().CustomAgent(kind); custom {
		return "custom agents do not load MCP servers"
	}
	switch kind {
	case transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode:
		return ""
	case transcript.AgentAgy:
		if !r.OwnHome() {
			return "Antigravity CLI reads its MCP servers from its home, which this task shares with others"
		}
		return ""
	}
	return kind + " does not load MCP servers"
}

// errToolsOldRunner is why a run on a runner of an older build gets no
// connections.
const errToolsOldRunner = "the runner is of an older build, which cannot keep a connection's credentials out of the sandbox: update the runner"

// holdTools leaves in r what can be held for a run of task about connections,
// and adds those it starts with. On a runner of an older build that is none.
func (o *Orchestrator) holdTools(ctx context.Context, task model.Task, run model.Run, r *model.SandboxRecipe) error {
	if task.RunnerID != "" {
		if rc := o.runnerConn(task.RunnerID); rc == nil || !rc.hello.Has(runnerapi.FeatureSandboxTools) {
			// The only word such a runner knows.
			r.Tools.Now = model.SandboxAgent
			return nil
		}
	}
	if task.IsQuestion() {
		return nil
	}
	conns, err := o.projectConnections(ctx, task.ProjectID)
	if err != nil {
		return fmt.Errorf("sandbox: read the connections: %w", err)
	}
	for _, c := range conns {
		if o.connectionUnavailable(ctx, task, c) != "" {
			continue
		}
		if c.Kind == model.ConnectionMCP {
			if o.loadsThroughGateway(run.AgentKind, r) == "" {
				r.Credentials = append(r.Credentials, model.SandboxCredential{Kind: model.SandboxService, Name: c.Name})
			}
			continue
		}
		v, err := o.connectionVerdict(ctx, task, run.ID, r.Tools.Now, c)
		if err != nil {
			return fmt.Errorf("sandbox: read the setting of connection %s: %w", c.Name, err)
		}
		if v == verdictAllow {
			giveConnection(r, c)
		}
	}
	return nil
}

// giveConnection puts an API connection in r, with its own host. What it holds
// may be a Git sign-in nobody recognised, so nothing holds the agent to its
// push rule any more.
func giveConnection(r *model.SandboxRecipe, c model.Connection) {
	cred := model.SandboxCredential{Kind: model.SandboxConnection, Name: c.Name}
	if slices.Contains(r.Credentials, cred) {
		return
	}
	r.Credentials = append(slices.Clone(r.Credentials), cred)
	pushByAgent(r)
	host, port, ok := connectionDestination(c)
	if !ok {
		return
	}
	rule, err := egress.ParseRule(net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil || rule.Wildcard || coveringHost(r.Hosts.List, rule.String()) != "" {
		return
	}
	r.Hosts.List = append(slices.Clone(r.Hosts.List), rule.String())
}

// connectionVerdict is verdictFor for an API connection.
func (o *Orchestrator) connectionVerdict(ctx context.Context, task model.Task, runID, rule string, c model.Connection) (toolVerdict, error) {
	rows, err := o.st.ConnectionTools(ctx, task.ProjectID, c.ID)
	if err != nil {
		return verdictRefuse, err
	}
	var known *model.ConnectionTool
	for i := range rows {
		if rows[i].Tool == "" {
			known = &rows[i]
		}
	}
	v := verdictFor(rule, known, "")
	if v != verdictAsk {
		return v, nil
	}
	asked, err := o.st.ListTaskSandboxQuestions(ctx, task.ID)
	if err != nil {
		return verdictRefuse, err
	}
	return answeredFor(asked, runID, model.SandboxQuestionConnection, c.ID, "", ""), nil
}

// overSharedHome covers the connections of projects without the sandbox, which
// lie in the home that tasks share, for what runs with that home.
func (o *Orchestrator) overSharedHome(home string) ([]container.Mount, error) {
	cfg := o.conf()
	if filepath.Clean(home) != filepath.Clean(cfg.Container.Home) {
		return nil, nil
	}
	return sandbox.HideConnections(home, filepath.Join(o.sandboxDir(), "empty"))
}

// --- launch ------------------------------------------------------------------

// prepareSandboxConnections is prepareConnectionsOn for a run with a recipe,
// which lists what it may load (holdTools).
func (o *Orchestrator) prepareSandboxConnections(ctx context.Context, h *host, task model.Task, run model.Run) runConnections {
	rc := runConnections{env: map[string]string{}}
	defer func() { o.recordConnections(ctx, task, run, rc) }()
	conns, err := o.projectConnections(ctx, task.ProjectID)
	if err != nil {
		o.log.Warn("load connections", "task", task.ID, "err", err)
		rc.skip("*", "connections could not be read: "+err.Error())
		return rc
	}
	if len(conns) > 0 && !o.moduleOn(ctx, task.ProjectID, modules.Connections) {
		conns = nil
	}
	var servers []model.Connection
	for _, c := range conns {
		why := o.connectionUnavailable(ctx, task, c)
		if run.Sandbox.Tools.Now == model.SandboxAgent {
			why = errToolsOldRunner
		} else if why == "" && c.Kind == model.ConnectionMCP {
			why = o.loadsThroughGateway(run.AgentKind, run.Sandbox)
		}
		if why != "" {
			rc.skip(c.Name, why)
			continue
		}
		if c.Kind == model.ConnectionMCP {
			servers = append(servers, c)
			continue
		}
		if !slices.Contains(run.Sandbox.Credentials, model.SandboxCredential{Kind: model.SandboxConnection, Name: c.Name}) {
			rc.skip(c.Name, notGiven(run.Sandbox))
			continue
		}
		var clashed []string
		for _, k := range c.EnvKeys {
			if !rc.setEnv(k, c.Env[k]) {
				clashed = append(clashed, k)
			}
		}
		if len(clashed) > 0 {
			rc.skip(c.Name, "loaded without variables another connection already set: "+strings.Join(clashed, ", "))
		}
		rc.loaded = append(rc.loaded, c.Name)
	}
	if err := o.gatewayMCP(ctx, h, task, run, servers, &rc); err != nil {
		o.log.Warn("write the MCP configuration", "task", task.ID, "err", err)
		for _, c := range servers {
			rc.skip(c.Name, "the MCP configuration file could not be written")
		}
		return rc
	}
	for _, c := range servers {
		rc.loaded = append(rc.loaded, c.Name)
	}
	return rc
}

// notGiven is why a run starts without an API connection.
func notGiven(r *model.SandboxRecipe) string {
	switch r.Tools.Now {
	case model.SandboxReading:
		return "a task in Read only gets no credentials"
	case model.SandboxAllowed:
		return "the project does not allow it to tasks that run without asking"
	}
	return "it is asked about when the task needs it, or the project refuses it"
}

const (
	// toolClientTimeout is how long a CLI waits for a call, in seconds: longer
	// than Delta Agent does, the question to a person included.
	toolClientTimeout = 420
	// toolClientStart is how long it waits for the list, which may start a
	// program first.
	toolClientStart = 200
)

// toolURL is where the agent of a task finds a connection: on its run's
// gateway, which every sandbox has at the same address.
func toolURL(taskID, connectionID string) string {
	return container.GatewayURL() + "/api/tasks/" + taskID + "/mcp/" + connectionID
}

// gatewayMCP points the agent's CLI at the run's gateway for each connection.
// The token is the run's own, and only its variable is named. Each CLI is told
// not to ask about these tools itself: the gateway does.
func (o *Orchestrator) gatewayMCP(ctx context.Context, h *host, task model.Task, run model.Run, conns []model.Connection, rc *runConnections) error {
	if run.AgentKind == transcript.AgentAgy && run.Sandbox.OwnHome() {
		// Also without connections: the task's home keeps the last run's file.
		return o.agyGatewayMCP(ctx, h, conns)
	}
	if len(conns) == 0 {
		return nil
	}
	servers := map[string]any{}
	switch run.AgentKind {
	case transcript.AgentClaude:
		var allowed []string
		for _, c := range conns {
			servers[c.Name] = map[string]any{"type": "http", "url": toolURL(task.ID, c.ID),
				"headers": map[string]string{"Authorization": "Bearer ${" + envPlatformToken + "}"}}
			allowed = append(allowed, "mcp__"+c.Name)
		}
		raw, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return err
		}
		rc.args = append(rc.args, "--mcp-config="+string(raw), "--allowedTools="+strings.Join(allowed, ","))
	case transcript.AgentCodex:
		for _, c := range conns {
			prefix := "mcp_servers." + c.Name + "."
			for _, set := range []string{
				"url=" + tomlString(toolURL(task.ID, c.ID)),
				"bearer_token_env_var=" + tomlString(envPlatformToken),
				"default_tools_approval_mode=" + tomlString("approve"),
				"tool_timeout_sec=" + strconv.Itoa(toolClientTimeout),
				"startup_timeout_sec=" + strconv.Itoa(toolClientStart),
			} {
				rc.args = append(rc.args, "-c", prefix+set)
			}
		}
	case transcript.AgentOpenCode:
		for _, c := range conns {
			servers[c.Name] = map[string]any{"type": "remote", "url": toolURL(task.ID, c.ID), "enabled": true, "oauth": false,
				"timeout": toolClientTimeout * 1000,
				"headers": map[string]string{"Authorization": "Bearer {env:" + envPlatformToken + "}"}}
			rc.opencodeTools = append(rc.opencodeTools, c.Name+"_*")
		}
		raw, err := json.Marshal(servers)
		if err != nil {
			return err
		}
		rc.opencodeServers = string(raw)
	}
	return nil
}

// opencodeGatewayConfig adds the gateway's servers to an OpenCode run's inline
// config (cfg, the mode's, or ""), and allows their tools: as the last rules,
// since the last that matches wins. It goes before what else is spliced in.
func opencodeGatewayConfig(cfg string, rc runConnections) string {
	if rc.opencodeServers == "" {
		return cfg
	}
	rules := make([]string, 0, len(rc.opencodeTools))
	for _, pattern := range rc.opencodeTools {
		rules = append(rules, jsonString(pattern)+`:"allow"`)
	}
	block := strings.Join(rules, ",") + `},"mcp":` + rc.opencodeServers + `}`
	cfg = strings.TrimSpace(cfg)
	head, ok := strings.CutSuffix(cfg, "}}")
	if !ok || !strings.Contains(head, `"permission":{`) {
		return `{"$schema":"https://opencode.ai/config.json","permission":{` + block
	}
	if !strings.HasSuffix(head, "{") {
		head += ","
	}
	return head + block
}

// agyBridge speaks MCP over stdio with Antigravity CLI and passes each request
// on to the gateway. The CLI sends a header only as it stands in its file, so
// this is what keeps even the run's token out of it: the program gets it from
// its environment. curl reads it from a file descriptor, not from its command
// line.
const agyBridge = `while IFS= read -r line; do
  answer=$(printf '%s' "$line" | curl -sS --max-time ` + "420" + ` -K /dev/fd/3 --data-binary @- "$DELTA_AGENT_URL/api/tasks/$DELTA_AGENT_TASK_ID/mcp/$1" 3<<EOF
header = "Content-Type: application/json"
header = "Authorization: Bearer $DELTA_AGENT_TOKEN"
EOF
)
  [ -n "$answer" ] && printf '%s\n' "$answer"
done`

// agyMCPFile is where Antigravity CLI reads its MCP servers, in its home.
var agyMCPFile = filepath.Join(".gemini", "config", "mcp_config.json")

// agyGatewayMCP writes that file in the task's own home.
func (o *Orchestrator) agyGatewayMCP(ctx context.Context, h *host, conns []model.Connection) error {
	servers := map[string]any{}
	for _, c := range conns {
		servers[c.Name] = map[string]any{"command": "sh", "args": []string{"-c", agyBridge, "sh", c.ID}}
	}
	raw, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return err
	}
	return h.writeFile(ctx, filepath.Join(h.readHome(), agyMCPFile), raw, 0o600)
}

// agyToolsLaunch lets Antigravity CLI call the gateway's tools: two of its modes
// deny every MCP tool, and the others ask about each call.
func agyToolsLaunch(perm permissionLaunch, run model.Run) permissionLaunch {
	if run.AgentKind != transcript.AgentAgy || run.Sandbox == nil || run.Sandbox.Tools.Now == model.SandboxAgent {
		return perm
	}
	const tools = "mcp(*)"
	settings := map[string]any{}
	args := slices.Clone(perm.Args)
	at := slices.Index(args, "--settings") + 1
	if at > 0 && at < len(args) {
		if json.Unmarshal([]byte(args[at]), &settings) != nil {
			return perm
		}
	} else {
		args = append(args, agySettings("")...)
		at = len(args) - 1
	}
	rules, _ := settings["permissions"].(map[string]any)
	if rules == nil {
		rules = map[string]any{}
	}
	if deny, ok := rules["deny"].([]any); ok {
		rules["deny"] = slices.DeleteFunc(deny, func(r any) bool { return r == tools })
	}
	rules["allow"] = []string{tools}
	settings["permissions"] = rules
	raw, err := json.Marshal(settings)
	if err != nil {
		return perm
	}
	args[at] = string(raw)
	perm.Args = args
	return perm
}

// --- an API connection while the run goes on -------------------------------------

// What became of a request for an API connection (ConnectionRequest.Status).
const (
	ConnectionGranted = "allowed"
	ConnectionAsked   = "asked"
)

// ConnectionRequest answers an agent that asked for an API connection.
type ConnectionRequest struct {
	Status string `json:"status"`
	// Variables name its values, which are read one by one.
	Variables []string               `json:"variables,omitempty"`
	Message   string                 `json:"message"`
	Question  *model.SandboxQuestion `json:"question,omitempty"`
}

// taskConnection is an API connection for the agent of a sandboxed run, with
// what the run may do with it.
func (o *Orchestrator) taskConnection(ctx context.Context, c Caller, taskID, idOrName string) (*model.Task, *model.Run, *model.Connection, toolVerdict, error) {
	fail := func(err error) (*model.Task, *model.Run, *model.Connection, toolVerdict, error) {
		return nil, nil, nil, verdictRefuse, err
	}
	if !c.Agent || c.TaskID == "" || c.TaskID != taskID {
		return fail(conflict("only the task's own agent uses its connections"))
	}
	task, run, err := o.sandboxedRun(ctx, taskID)
	if err != nil {
		return fail(err)
	}
	conn, err := o.projectConnection(ctx, task.ProjectID, idOrName)
	if err != nil {
		return fail(err)
	}
	if conn.Kind != model.ConnectionAPI {
		return fail(fmt.Errorf("%w: %s is an MCP server: its tools are in your session", ErrInvalid, conn.Name))
	}
	if why := o.connectionUnavailable(ctx, *task, *conn); why != "" {
		return fail(humanGate("%s: %s", conn.Name, why))
	}
	v, err := o.connectionVerdict(ctx, *task, run.ID, run.Sandbox.Tools.Now, *conn)
	if err != nil {
		return fail(err)
	}
	if v == verdictRefuse {
		return fail(humanGate("%s is not available to this task: %s. Go on without it", conn.Name, refusedConnection(run.Sandbox)))
	}
	return task, run, conn, v, nil
}

func refusedConnection(r *model.SandboxRecipe) string {
	switch r.Tools.Now {
	case model.SandboxReading:
		return "a task in Read only gets no credentials"
	case model.SandboxAllowed:
		return "it runs without asking anybody, and the project does not allow it to such tasks"
	}
	return "a person or the project refused it"
}

// RequestTaskConnection asks a person for an API connection, once per task.
func (o *Orchestrator) RequestTaskConnection(ctx context.Context, c Caller, taskID, idOrName, reason string) (*ConnectionRequest, error) {
	task, run, conn, v, err := o.taskConnection(ctx, c, taskID, idOrName)
	if err != nil {
		return nil, err
	}
	granted := &ConnectionRequest{Status: ConnectionGranted, Variables: conn.EnvKeys,
		Message: conn.Name + " is allowed for this task. Read its values as described under Connections in your context."}
	if v == verdictAllow {
		return granted, o.grantConnection(ctx, *task, run.ID, *conn)
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		return nil, fmt.Errorf("%w: reason is required: say what this task needs the connection for", ErrInvalid)
	}
	if utf8.RuneCountInString(reason) > maxSecretReason {
		return nil, fmt.Errorf("%w: reason is longer than %d characters", ErrInvalid, maxSecretReason)
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	q := model.SandboxQuestion{
		Kind: model.SandboxQuestionConnection, ConnectionID: conn.ID, Connection: conn.Name,
		Reason: plainLine(mask.Mask(reason), maxSecretReason),
	}
	if host, port, ok := connectionDestination(*conn); ok {
		q.Host, q.Port = host, port
	}
	id, _, v, err := o.raiseConnection(ctx, *task, run.ID, q, false)
	switch {
	case err != nil:
		return nil, conflict("%s", err.Error())
	case v == verdictAllow:
		return granted, nil
	case v == verdictRefuse:
		return nil, humanGate("a person did not allow %s; go on without it", conn.Name)
	}
	stored, err := o.st.GetSandboxQuestion(ctx, id)
	if err != nil {
		return nil, err
	}
	return &ConnectionRequest{Status: ConnectionAsked, Question: stored,
		Message: fmt.Sprintf("A person is asked whether this task may use %s. Go on with other work, or end your turn: you get a message when they answer.", conn.Name)}, nil
}

// ReadTaskConnection is one value of an API connection the run may use.
func (o *Orchestrator) ReadTaskConnection(ctx context.Context, c Caller, taskID, idOrName, variable string) (string, error) {
	task, run, conn, v, err := o.taskConnection(ctx, c, taskID, idOrName)
	if err != nil {
		return "", err
	}
	if v != verdictAllow {
		return "", &ConsentError{Code: ConsentRequired, Message: fmt.Sprintf(
			"%s asks first: POST /api/tasks/%s/connections/%s/request with {\"reason\": \"...\"}, then end your turn and wait for the human", conn.Name, taskID, conn.Name)}
	}
	value, ok := conn.Env[variable]
	if !ok {
		return "", fmt.Errorf("%w: %s has no variable %s", ErrNotFound, conn.Name, plainLine(variable, 80))
	}
	// The setting may have changed since the start: the recipe says what the
	// run got, and its host opens with it.
	if err := o.grantConnection(ctx, *task, run.ID, *conn); err != nil {
		return "", err
	}
	if o.noteOnce(run.ID, "used\x00"+conn.ID) {
		o.timeline(ctx, taskID, run.ID, "connection.used", map[string]any{"connection": conn.ID, "name": conn.Name})
	}
	return value, nil
}

// grantConnection records that a live run has an API connection from now on,
// and opens its host.
func (o *Orchestrator) grantConnection(ctx context.Context, task model.Task, runID string, c model.Connection) error {
	o.asks.mu.Lock()
	run, err := o.st.GetRun(ctx, runID)
	if err == nil {
		err = o.grantRecipe(ctx, run, c)
	}
	o.asks.mu.Unlock()
	if err != nil {
		return err
	}
	o.openConnectionHost(ctx, *run, c)
	return nil
}

// grantRecipe adds an API connection to the stored recipe of a run. The caller
// holds o.asks.mu, so that two of them do not undo each other.
func (o *Orchestrator) grantRecipe(ctx context.Context, run *model.Run, c model.Connection) error {
	if run.Sandbox == nil {
		return conflict("this run does not use its connections through Delta Agent")
	}
	r := *run.Sandbox
	giveConnection(&r, c)
	if len(r.Credentials) == len(run.Sandbox.Credentials) {
		return nil
	}
	if err := o.st.SetRunSandbox(ctx, run.ID, &r); err != nil {
		return err
	}
	run.Sandbox = &r
	o.mu.Lock()
	if ar := o.active[run.TaskID]; ar != nil && ar.run.ID == run.ID {
		ar.run.Sandbox = &r
	}
	o.mu.Unlock()
	return nil
}

// openConnectionHost opens the host of an API connection in the gateway of a
// run that is going on. A person entered the address, so a private one is meant.
func (o *Orchestrator) openConnectionHost(ctx context.Context, run model.Run, c model.Connection) {
	host, port, ok := connectionDestination(c)
	if !ok || run.Sandbox == nil || run.Sandbox.Network == model.SandboxDirect {
		return
	}
	if _, err := o.answerGateway(ctx, run, host, port, egress.Answer{Open: true, Private: true}); err != nil {
		// The recipe opens it once the gateway is opened again.
		o.log.Info("connection: the gateway was not reached", "task", run.TaskID, "run", run.ID, "err", err)
	}
}

// --- context -----------------------------------------------------------------

// sandboxConnectionsSection is connectionsSection for a project with the
// sandbox on. The context is written once and a queued task's mode can still
// change, so it says what holds in every mode.
func (o *Orchestrator) sandboxConnectionsSection(ctx context.Context, projectID string) (string, error) {
	projectID = strings.TrimSpace(projectID)
	conns, err := o.projectConnections(ctx, projectID)
	if err != nil {
		return "", err
	}
	var servers, apis []string
	for _, c := range conns {
		if c.Unreadable || c.Locked || o.sandboxUnavailable(ctx, projectID, c) != "" {
			continue
		}
		if len(servers)+len(apis) == maxContextConnections {
			apis = append(apis, fmt.Sprintf("- … and %d more", len(conns)-maxContextConnections))
			break
		}
		line := "- " + c.Name
		if c.Kind == model.ConnectionAPI {
			if c.URL != "" {
				line += " (" + c.URL + ")"
			}
			if len(c.EnvKeys) > 0 {
				line += ", values " + strings.Join(c.EnvKeys, ", ")
			}
		}
		if d := shortDescription(c.Description); d != "" {
			line += ": " + d
		}
		if c.Kind == model.ConnectionMCP {
			servers = append(servers, line)
		} else {
			apis = append(apis, line)
		}
	}
	if len(servers)+len(apis) == 0 {
		return "", nil
	}
	var b strings.Builder
	b.WriteString("## Connections\n" +
		"Delta Agent connects this task to these services. Use one when the work calls for it.")
	if len(servers) > 0 {
		b.WriteString("\n\nMCP servers, whose tools are in your session. Delta Agent holds their credentials\n" +
			"and checks each call: by the project's settings a tool is allowed, refused or asked\n" +
			"about. A call that is asked about waits up to 30 seconds; after that you get a\n" +
			"message when the human answers, so go on with other work and do not keep trying.\n\n" +
			strings.Join(servers, "\n"))
	}
	if len(apis) > 0 {
		const at = `"$DELTA_AGENT_URL/api/tasks/$DELTA_AGENT_TASK_ID/connections/NAME/`
		b.WriteString("\n\nAPIs. Their values are in your shell when the project allows it to this task.\n" +
			"When a variable is not set, ask for the connection once, with the reason:\n\n" +
			`    curl -s -X POST -H "Authorization: Bearer ${DELTA_AGENT_TOKEN:-}" -H "Content-Type: application/json" \` + "\n" +
			"      " + at + `request" -d '{"reason":"what this task needs it for"}'` + "\n\n" +
			"Once it is allowed, read a value inside the command that uses it, and never print,\n" +
			"log or commit it:\n\n" +
			`    "$(curl -sf -H "Authorization: Bearer ${DELTA_AGENT_TOKEN:-}" ` + at + `values/VARIABLE")"` + "\n\n" +
			strings.Join(apis, "\n"))
	}
	return b.String(), nil
}

// connectionGone turns a connection that no longer reaches the project into a
// refusal of the answer about it.
func connectionGone(err error) error {
	if errors.Is(err, ErrNotFound) {
		return conflict("the connection does not reach this project any more")
	}
	return err
}
