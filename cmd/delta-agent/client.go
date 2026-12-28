package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Shared HTTP client, authentication, project resolution and client state used
// by `delta-agent pause`, `resume`, `stop-all`, `task`, `issue`, `project` and
// `mcp`.

const (
	// apiRequestTimeout bounds one CLI or MCP request to the server.
	apiRequestTimeout = 30 * time.Second
	// maxAPIResponseBytes bounds one response read from the server (fits the
	// largest artifact HTML or raw image plus JSON escaping overhead).
	maxAPIResponseBytes = 16 << 20
	// cliStateFileName stores the active project per server for `project use`.
	// It never stores tokens.
	cliStateFileName = "cli.json"
	// sessionRefreshMargin refreshes a locally minted operator session this
	// long before it expires.
	sessionRefreshMargin = time.Minute
)

// apiError carries a non-2xx HTTP response from the Platform server.
type apiError struct {
	Status  int
	Code    string
	Message string
	Hint    string
}

func (e *apiError) Error() string {
	switch {
	case e.Status == http.StatusUnauthorized:
		if e.Message != "" && e.Code != "" && e.Code != "unauthorized" {
			return fmt.Sprintf("%s (%s)", e.Message, e.Code)
		}
		return "the server wants the operator token: set DELTA_AGENT_TOKEN (or [server] token)"
	case e.Message != "":
		msg := e.Message
		if e.Code != "" {
			msg = fmt.Sprintf("%s (%s)", msg, e.Code)
		}
		if e.Hint != "" {
			msg += " — " + e.Hint
		}
		return msg
	case e.Code != "":
		return fmt.Sprintf("HTTP %d (%s)", e.Status, e.Code)
	default:
		return fmt.Sprintf("HTTP %d", e.Status)
	}
}

func newDefaultHTTPClient() *http.Client { return &http.Client{} }

// platformClient calls the running server's JSON API.
type platformClient struct {
	base    string
	token   string
	project string
	http    *http.Client
	// refresh, when non-nil, mints or renews a short-lived local operator
	// session for the configured server. It is nil whenever an explicit token
	// (DELTA_AGENT_TOKEN or [server] token) or remote URL is in use, so a run
	// token or remote client never escalates.
	refresh func(force bool) (string, error)
}

func (c platformClient) currentToken(force bool) (string, error) {
	if c.token != "" {
		return c.token, nil
	}
	if c.refresh == nil {
		return "", nil
	}
	return c.refresh(force)
}

// do sends one JSON request and decodes a 2xx answer into out.
func (c platformClient) do(ctx context.Context, method, path string, body, out any) error {
	return c.doProject(ctx, method, path, "", body, out)
}

// doProject is do with an optional X-Platform-Project override.
func (c platformClient) doProject(ctx context.Context, method, path, project string, body, out any) error {
	raw, _, err := c.doRaw(ctx, method, path, project, body)
	if err != nil {
		return err
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// doRaw sends one request and returns the raw 2xx response bytes and content type.
func (c platformClient) doRaw(ctx context.Context, method, path, project string, body any) ([]byte, string, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, "", err
		}
	}
	proj := strings.TrimSpace(project)
	if proj == "" {
		proj = strings.TrimSpace(c.project)
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = newDefaultHTTPClient()
	}
	for attempt := range 2 {
		token, err := c.currentToken(attempt > 0)
		if err != nil {
			return nil, "", fmt.Errorf("sign in to the server: %w (or set DELTA_AGENT_TOKEN)", err)
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
		if err != nil {
			return nil, "", err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if proj != "" {
			req.Header.Set("X-Platform-Project", proj)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			var netErr *net.OpError
			if errors.As(err, &netErr) {
				return nil, "", fmt.Errorf("Delta Agent is not reachable at %s (is the server running?): %w", c.base, err)
			}
			return nil, "", err
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, "", readErr
		}
		if len(raw) > maxAPIResponseBytes {
			return nil, "", fmt.Errorf("response from %s %s exceeds %d MiB", method, path, maxAPIResponseBytes>>20)
		}
		if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
			return raw, resp.Header.Get("Content-Type"), nil
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && c.token == "" && c.refresh != nil {
			continue
		}
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
				Hint    string `json:"hint"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return nil, "", &apiError{
			Status:  resp.StatusCode,
			Code:    e.Error.Code,
			Message: e.Error.Message,
			Hint:    e.Error.Hint,
		}
	}
	return nil, "", &apiError{Status: http.StatusUnauthorized, Code: "unauthorized"}
}

// resolveProject finds a project id by id, name (any case) or working directory.
func (c platformClient) resolveProject(ctx context.Context, ref string) (string, error) {
	p, err := c.resolveProjectDetail(ctx, ref)
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

// resolveProjectDetail finds the full project matching ref.
func (c platformClient) resolveProjectDetail(ctx context.Context, ref string) (model.Project, error) {
	var body struct {
		Projects []model.Project `json:"projects"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/projects", nil, &body); err != nil {
		return model.Project{}, err
	}
	id, err := matchProject(body.Projects, ref)
	if err != nil {
		return model.Project{}, err
	}
	for _, p := range body.Projects {
		if p.ID == id {
			return p, nil
		}
	}
	return model.Project{}, fmt.Errorf("no project matches %q (give its id, name or path)", ref)
}

// resolveProjectRef passes an explicit prj_ id straight through and resolves
// names or paths via GET /api/projects.
func (c platformClient) resolveProjectRef(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if strings.HasPrefix(ref, "prj_") {
		return ref, nil
	}
	return c.resolveProject(ctx, ref)
}

// matchProject finds the project ref names in projects: its id, name (any
// case) or working directory.
func matchProject(projects []model.Project, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	path := filepath.Clean(config.Expand(ref))
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	var matches []model.Project
	for _, p := range projects {
		if p.ID == ref {
			return p.ID, nil
		}
		if strings.EqualFold(p.Name, ref) || (p.Path != "" && filepath.Clean(p.Path) == path) {
			matches = append(matches, p)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no project matches %q (give its id, name or path)", ref)
	case 1:
		return matches[0].ID, nil
	}
	ids := make([]string, len(matches))
	for i, p := range matches {
		ids[i] = p.ID
	}
	return "", fmt.Errorf("%q matches %d projects (%s); give its id", ref, len(matches), strings.Join(ids, ", "))
}

// serverBaseURL is the server's base URL: the flag, DELTA_AGENT_URL, or the
// configured listen address with a wildcard host read as loopback.
func serverBaseURL(flagURL string, cfg config.Config, getenv func(string) string) string {
	if v := firstNonEmpty(flagURL, getenv("DELTA_AGENT_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	addr := strings.TrimSpace(cfg.Server.Addr)
	host, port := addr, ""
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host, port = h, p
	}
	host = strings.Trim(host, "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	authority := host
	if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if port != "" {
		authority += ":" + port
	}
	return "http://" + authority
}

// sessionMinter caches and renews locally minted operator sessions so
// long-lived clients such as `platform mcp` keep working past the 15-minute
// session lifetime.
type sessionMinter struct {
	mu      sync.Mutex
	mint    func() (string, error)
	ttl     time.Duration
	token   string
	expires time.Time
	now     func() time.Time
}

func newSessionMinter(ttl time.Duration, mint func() (string, error)) *sessionMinter {
	if ttl <= 0 || ttl > orchestrator.SignInLinkLifetime {
		ttl = orchestrator.SignInLinkLifetime
	}
	return &sessionMinter{mint: mint, ttl: ttl, now: time.Now}
}

func (m *sessionMinter) get(force bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	margin := sessionRefreshMargin
	if m.ttl <= 2*margin {
		margin = m.ttl / 4
	}
	if !force && m.token != "" && now.Add(margin).Before(m.expires) {
		return m.token, nil
	}
	tok, err := m.mint()
	if err != nil {
		return "", err
	}
	m.token = tok
	m.expires = now.Add(m.ttl)
	return tok, nil
}

// applyOfflinePolicy refuses non-loopback targets and disables redirects when
// [network] offline is enabled.
func applyOfflinePolicy(cfg config.Config, api *platformClient) error {
	if !cfg.Network.Offline {
		return nil
	}
	target, err := url.Parse(api.base)
	if err != nil || config.ListensBeyondLoopback(target.Host) {
		return errors.New("offline mode requires a loopback Delta Agent address")
	}
	base := api.http
	if base == nil {
		base = newDefaultHTTPClient()
	}
	local := *base
	local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	api.http = &local
	return nil
}

// cliState holds non-secret client preferences (currently the selected project
// per server base URL).
type cliState struct {
	ByServer map[string]string `json:"by_server,omitempty"`
}

func defaultCLIStatePath(cfgPath string) (string, error) {
	if strings.TrimSpace(cfgPath) != "" {
		return filepath.Join(filepath.Dir(config.Expand(cfgPath)), cliStateFileName), nil
	}
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, cliStateFileName), nil
}

func loadCLIState(path string) (cliState, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cliState{}, nil
	}
	if err != nil {
		return cliState{}, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return cliState{}, nil
	}
	var st cliState
	if err := json.Unmarshal(raw, &st); err != nil {
		return cliState{}, fmt.Errorf("read %s: %w", path, err)
	}
	return st, nil
}

func saveCLIState(path string, st cliState) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".cli-*.json.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// apiCLI wires environment, streams, configuration, state and HTTP transport
// for the task, issue, project and mcp commands so tests can substitute fakes.
type apiCLI struct {
	getenv     func(string) string
	in         io.Reader
	out        io.Writer
	errOut     io.Writer
	loadConfig func(path string) (config.Config, error)
	statePath  func(cfgPath string) (string, error)
	client     *http.Client
	signIn     func(cfg config.Config, lifetime time.Duration) (string, error)
}

func defaultAPICLI() apiCLI {
	return apiCLI{
		getenv: os.Getenv,
		in:     os.Stdin,
		out:    os.Stdout,
		errOut: os.Stderr,
		loadConfig: func(path string) (config.Config, error) {
			cfg, err := config.LoadReadOnly(path)
			if err != nil {
				return cfg, err
			}
			effective, _, err := effectiveConfig(context.Background(), cfg)
			if err != nil {
				effective.Network.Offline = true
			}
			return effective, nil
		},
		statePath: defaultCLIStatePath,
		client:    newDefaultHTTPClient(),
		signIn: func(cfg config.Config, lifetime time.Duration) (string, error) {
			if !cfg.Server.AuthConfigured() {
				return "", nil
			}
			return orchestrator.MintOperatorSession(cfg, lifetime)
		},
	}
}

type apiConn struct {
	client        platformClient
	getenv        func(string) string
	projectRef    string
	projectSource string // "flag", "env", "saved" or ""
	isRunToken    bool
	stateFile     string
	state         cliState
}

// connect builds a platformClient for cfgPath/urlFlag/projectFlag without
// creating config.toml or making network requests yet.
func (c apiCLI) connect(cfgPath, urlFlag, projectFlag string, ignoreSavedProject bool) (apiConn, error) {
	cfg, err := c.loadConfig(cfgPath)
	if err != nil {
		return apiConn{}, err
	}
	base := serverBaseURL(urlFlag, cfg, c.getenv)
	token := firstNonEmpty(c.getenv("DELTA_AGENT_TOKEN"), cfg.Server.Token)
	conn := apiConn{
		client: platformClient{
			base:  base,
			token: token,
			http:  c.client,
		},
		getenv:     c.getenv,
		isRunToken: orchestrator.IsRunToken(token),
	}
	if err := applyOfflinePolicy(cfg, &conn.client); err != nil {
		return apiConn{}, err
	}
	// Only mint a local operator session when no explicit token and no
	// external server URL were supplied.
	if token == "" && c.signIn != nil && firstNonEmpty(urlFlag, c.getenv("DELTA_AGENT_URL")) == "" && cfg.Server.AuthConfigured() {
		ttl := orchestrator.SignInLinkLifetime
		minter := newSessionMinter(ttl, func() (string, error) {
			return c.signIn(cfg, ttl)
		})
		conn.client.refresh = minter.get
	}
	if c.statePath != nil {
		p, err := c.statePath(cfgPath)
		if err != nil {
			return apiConn{}, err
		}
		conn.stateFile = p
		if st, err := loadCLIState(p); err == nil {
			conn.state = st
		} else {
			return apiConn{}, err
		}
	}
	switch {
	case strings.TrimSpace(projectFlag) != "":
		conn.projectRef = strings.TrimSpace(projectFlag)
		conn.projectSource = "flag"
	case ignoreSavedProject:
	case strings.TrimSpace(c.getenv("DELTA_AGENT_PROJECT_ID")) != "":
		conn.projectRef = strings.TrimSpace(c.getenv("DELTA_AGENT_PROJECT_ID"))
		conn.projectSource = "env"
	case conn.state.ByServer != nil && strings.TrimSpace(conn.state.ByServer[base]) != "":
		conn.projectRef = strings.TrimSpace(conn.state.ByServer[base])
		conn.projectSource = "saved"
	}
	return conn, nil
}

// dialogAnswerBody encodes a DialogAnswer without dropping an explicit empty
// multi-select slice: orchestrator.DialogAnswer tags Selected with omitempty,
// which would omit [] and fail server validation.
func dialogAnswerBody(a orchestrator.DialogAnswer) map[string]any {
	body := map[string]any{"dialog_id": a.DialogID}
	if a.Option != nil {
		body["option"] = *a.Option
	}
	if a.Selected != nil {
		body["selected"] = a.Selected
	}
	if a.Text != "" {
		body["text"] = a.Text
	}
	if a.Cancel {
		body["cancel"] = true
	}
	return body
}

// issueCreatePayload marshals POST /api/issues without empty or null optional
// fields (orchestrator.IssueInput omits omitempty on SourceTaskID).
type issueCreatePayload struct {
	Title        string             `json:"title"`
	Description  *string            `json:"description,omitempty"`
	ProjectID    string             `json:"project_id,omitempty"`
	Status       *model.IssueStatus `json:"status,omitempty"`
	Priority     *int               `json:"priority,omitempty"`
	Labels       *[]string          `json:"labels,omitempty"`
	Assignee     *string            `json:"assignee,omitempty"`
	ParentID     *string            `json:"parent_id,omitempty"`
	BlockedBy    *[]string          `json:"blocked_by,omitempty"`
	SourceTaskID string             `json:"source_task_id,omitempty"`
}
