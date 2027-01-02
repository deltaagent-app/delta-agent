package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// delta-agent mcp runs a stdio Model Context Protocol (MCP) server over the
// Delta Agent HTTP API. Every tool and resource request goes through the server's
// normal authentication, role, project-scope and human-gate checks.

const (
	mcpUsage = `usage:
  delta-agent mcp [--project ID|NAME|PATH] [--url URL] [--config PATH]

Runs a stdio MCP server exposing Delta Agent tasks, issues, projects and artifacts
over the HTTP API. Uses DELTA_AGENT_URL / [server] addr and DELTA_AGENT_TOKEN /
[server] token (or a local operator session when targeting this machine's
configured server without an explicit token). All API auth and human-gate rules
apply.
`
	maxMCPLineBytes          = 16 << 20
	mcpDefaultVersion        = "2025-03-26"
	mcpArtifactURIPrefix     = "platform://artifacts/"
	mcpArtifactURITemplate   = "platform://artifacts/{id}"
	mcpServerInstructions    = "Drive Delta Agent over its HTTP API: create/list/inspect/reply/approve/stop/complete tasks, create/list issues, list projects, and list/fetch artifacts. All server auth, project scope, and human-gate rules apply."
	jsonRPCCodeParseError    = -32700
	jsonRPCCodeInvalidReq    = -32600
	jsonRPCCodeMethodMissing = -32601
	jsonRPCCodeInvalidParams = -32602
)

var mcpSupportedVersions = []string{
	"2025-11-25",
	"2025-06-18",
	"2025-03-26",
	"2024-11-05",
}

func runMCP(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(defaultAPICLI().runMCP(ctx, args))
}

func (c apiCLI) runMCP(ctx context.Context, args []string) int {
	fs := c.newFlagSet("mcp")
	cfgPath := fs.String("config", "", "configuration file")
	urlFlag := fs.String("url", "", "server base URL (default: DELTA_AGENT_URL, else [server] addr)")
	projectFlag := fs.String("project", "", "default project id, name or path")
	if err := parseInterspersedFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		if fs.Arg(0) == "help" {
			fmt.Fprint(c.errOut, mcpUsage)
			return 0
		}
		fmt.Fprintf(c.errOut, "mcp: unexpected argument %q\n%s", fs.Arg(0), mcpUsage)
		return 2
	}
	conn, err := c.connect(*cfgPath, *urlFlag, *projectFlag, false)
	if err != nil {
		return c.failf("mcp", err)
	}
	srv := newMCPServer(conn, conn.getenv, c.in, c.out, c.errOut)
	if err := srv.serve(ctx); err != nil {
		return c.failf("mcp", err)
	}
	return 0
}

type mcpServer struct {
	conn   apiConn
	getenv func(string) string
	in     io.Reader
	out    io.Writer
	errOut io.Writer
	outMu  sync.Mutex
}

func newMCPServer(conn apiConn, getenv func(string) string, in io.Reader, out, errOut io.Writer) *mcpServer {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	return &mcpServer{conn: conn, getenv: getenv, in: in, out: out, errOut: errOut}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolAnnotations struct {
	ReadOnlyHint bool `json:"readOnlyHint"`
}

type mcpToolDef struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	InputSchema map[string]any     `json:"inputSchema"`
	Annotations mcpToolAnnotations `json:"annotations"`
}

type mcpContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
}

type mcpToolResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

type mcpResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

type mcpResourceContent struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

func (s *mcpServer) serve(ctx context.Context) error {
	reader := bufio.NewReaderSize(s.in, 64<<10)
	for {
		if ctx.Err() != nil {
			return nil
		}
		line, err := readMCPLine(reader, maxMCPLineBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			if errors.Is(err, errMCPLineTooLong) {
				_ = s.writeError(json.RawMessage("null"), jsonRPCCodeParseError, err.Error())
				continue
			}
			return err
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = s.writeError(json.RawMessage("null"), jsonRPCCodeParseError, "parse error: "+err.Error())
			continue
		}
		isNotification := len(bytes.TrimSpace(req.ID)) == 0
		if req.JSONRPC != "2.0" || req.Method == "" {
			if !isNotification {
				_ = s.writeError(req.ID, jsonRPCCodeInvalidReq, "invalid JSON-RPC 2.0 request")
			}
			continue
		}
		if isNotification {
			continue
		}
		s.handleRequest(ctx, req)
	}
}

var errMCPLineTooLong = errors.New("JSON-RPC message exceeds 16 MiB limit")

// readMCPLine reads one newline-delimited message up to limit bytes. Lines over
// limit are drained through the next newline so the stream stays synchronized.
func readMCPLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	tooLong := false
	for {
		frag, err := r.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) > limit {
				tooLong = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && (len(buf) > 0 || tooLong) {
				if tooLong {
					return nil, errMCPLineTooLong
				}
				return buf, nil
			}
			return nil, err
		}
		if tooLong {
			return nil, errMCPLineTooLong
		}
		return buf, nil
	}
}

func (s *mcpServer) writeResult(id json.RawMessage, result any) error {
	return s.writeMessage(rpcResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *mcpServer) writeError(id json.RawMessage, code int, msg string) error {
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	return s.writeMessage(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: msg},
	})
}

func (s *mcpServer) writeMessage(resp rpcResponse) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, err = s.out.Write(raw)
	return err
}

func (s *mcpServer) handleRequest(ctx context.Context, req rpcRequest) {
	switch req.Method {
	case "initialize":
		var in struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &in)
		proto := mcpDefaultVersion
		if slices.Contains(mcpSupportedVersions, in.ProtocolVersion) {
			proto = in.ProtocolVersion
		}
		_ = s.writeResult(req.ID, map[string]any{
			"protocolVersion": proto,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "delta-agent",
				"version": version,
			},
			"instructions": mcpServerInstructions,
		})
	case "ping":
		_ = s.writeResult(req.ID, map[string]any{})
	case "tools/list":
		_ = s.writeResult(req.ID, map[string]any{"tools": mcpTools()})
	case "tools/call":
		var in struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &in); err != nil || in.Name == "" {
			_ = s.writeError(req.ID, jsonRPCCodeInvalidParams, "tools/call requires name and optional arguments")
			return
		}
		if !isKnownMCPTool(in.Name) {
			_ = s.writeError(req.ID, jsonRPCCodeInvalidParams, "unknown tool: "+in.Name)
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, apiRequestTimeout)
		defer cancel()
		res := s.callTool(callCtx, in.Name, in.Arguments)
		_ = s.writeResult(req.ID, res)
	case "resources/templates/list":
		_ = s.writeResult(req.ID, map[string]any{
			"resourceTemplates": []map[string]any{
				{
					"uriTemplate": mcpArtifactURITemplate,
					"name":        "Platform artifact",
					"description": "Read a Platform artifact (HTML document or image) by id.",
				},
			},
		})
	case "resources/list":
		callCtx, cancel := context.WithTimeout(ctx, apiRequestTimeout)
		defer cancel()
		resources, err := s.listArtifactResources(callCtx)
		if err != nil {
			_ = s.writeError(req.ID, rpcErrCode(err), err.Error())
			return
		}
		_ = s.writeResult(req.ID, map[string]any{"resources": resources})
	case "resources/read":
		var in struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &in); err != nil || strings.TrimSpace(in.URI) == "" {
			_ = s.writeError(req.ID, jsonRPCCodeInvalidParams, "resources/read requires uri")
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, apiRequestTimeout)
		defer cancel()
		contents, err := s.readArtifactResource(callCtx, in.URI)
		if err != nil {
			_ = s.writeError(req.ID, rpcErrCode(err), err.Error())
			return
		}
		_ = s.writeResult(req.ID, map[string]any{"contents": contents})
	default:
		_ = s.writeError(req.ID, jsonRPCCodeMethodMissing, "method not found: "+req.Method)
	}
}

func rpcErrCode(err error) int {
	var invalid invalidURIError
	if errors.As(err, &invalid) {
		return jsonRPCCodeInvalidParams
	}
	return -32000
}

type invalidURIError struct{ msg string }

func (e invalidURIError) Error() string { return e.msg }

func (s *mcpServer) resolveProject(ctx context.Context, explicit string, allowDefault bool) (string, error) {
	ref := strings.TrimSpace(explicit)
	if ref == "" && allowDefault {
		ref = s.conn.projectRef
	}
	if ref == "" {
		return "", nil
	}
	return s.conn.client.resolveProjectRef(ctx, ref)
}

func decodeToolArgs(raw json.RawMessage, dst any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func jsonToolResult(v any) mcpToolResult {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return errToolResult(err)
	}
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: strings.TrimSuffix(buf.String(), "\n")}}}
}

func errToolResult(err error) mcpToolResult {
	return mcpToolResult{
		Content: []mcpContent{{Type: "text", Text: err.Error()}},
		IsError: true,
	}
}

func (s *mcpServer) callTool(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "task_new":
		var args struct {
			Title          string   `json:"title"`
			Prompt         string   `json:"prompt"`
			Project        string   `json:"project"`
			RepoPath       string   `json:"repo_path"`
			AgentKind      string   `json:"agent_kind"`
			AgentModel     *string  `json:"agent_model"`
			AgentEffort    *string  `json:"agent_effort"`
			AgentAccount   *string  `json:"agent_account"`
			PermissionMode *string  `json:"permission_mode"`
			ProfileID      string   `json:"profile_id"`
			TemplateID     string   `json:"template_id"`
			IssueID        string   `json:"issue_id"`
			ParentID       string   `json:"parent_id"`
			DependsOn      string   `json:"depends_on"`
			RubricID       string   `json:"rubric_id"`
			Worktree       *bool    `json:"worktree"`
			Autostart      *bool    `json:"autostart"`
			ArtifactIDs    []string `json:"artifact_ids"`
			Sandbox        *struct {
				Hosts     *[]string `json:"hosts"`
				OnlyHosts *[]string `json:"only_hosts"`
				CPUs      *string   `json:"cpus"`
				Memory    *string   `json:"memory"`
			} `json:"sandbox"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		if strings.TrimSpace(args.Title) == "" || strings.TrimSpace(args.Prompt) == "" {
			return errToolResult(errors.New("title and prompt are required"))
		}
		proj, err := s.resolveProject(ctx, args.Project, true)
		if err != nil {
			return errToolResult(err)
		}
		in := orchestrator.CreateTaskInput{
			Title:          strings.TrimSpace(args.Title),
			Prompt:         args.Prompt,
			ProjectID:      proj,
			RepoPath:       strings.TrimSpace(args.RepoPath),
			AgentKind:      strings.TrimSpace(args.AgentKind),
			AgentModel:     args.AgentModel,
			AgentEffort:    args.AgentEffort,
			AgentAccount:   args.AgentAccount,
			PermissionMode: args.PermissionMode,
			ProfileID:      strings.TrimSpace(args.ProfileID),
			TemplateID:     strings.TrimSpace(args.TemplateID),
			IssueID:        strings.TrimSpace(args.IssueID),
			ParentID:       strings.TrimSpace(args.ParentID),
			DependsOn:      strings.TrimSpace(args.DependsOn),
			RubricID:       strings.TrimSpace(args.RubricID),
			Worktree:       args.Worktree,
			Autostart:      args.Autostart,
			ArtifactIDs:    args.ArtifactIDs,
		}
		if sb := args.Sandbox; sb != nil {
			in.Sandbox = &orchestrator.SandboxInput{Hosts: sb.Hosts, OnlyHosts: sb.OnlyHosts, CPUs: sb.CPUs, Memory: sb.Memory}
		}
		var task model.TaskView
		if err := s.conn.client.doProject(ctx, http.MethodPost, "/api/tasks", proj, in, &task); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(task)

	case "task_list":
		var args struct {
			Project   string   `json:"project"`
			All       bool     `json:"all"`
			Status    []string `json:"status"`
			AgentKind string   `json:"agent_kind"`
			ProfileID string   `json:"profile_id"`
			Repo      string   `json:"repo"`
			Query     string   `json:"q"`
			Limit     int      `json:"limit"`
			Offset    int      `json:"offset"`
			Sort      string   `json:"sort"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		if args.All && strings.TrimSpace(args.Project) != "" {
			return errToolResult(errors.New("pass either all or project, not both"))
		}
		proj, err := s.resolveProject(ctx, args.Project, !args.All)
		if err != nil {
			return errToolResult(err)
		}
		q := url.Values{}
		if len(args.Status) > 0 {
			q.Set("status", strings.Join(args.Status, ","))
		}
		if args.AgentKind != "" {
			q.Set("agent_kind", args.AgentKind)
		}
		if args.ProfileID != "" {
			q.Set("profile_id", args.ProfileID)
		}
		if args.Repo != "" {
			q.Set("repo", args.Repo)
		}
		if args.Query != "" {
			q.Set("q", args.Query)
		}
		if args.Limit > 0 {
			q.Set("limit", strconv.Itoa(args.Limit))
		}
		if args.Offset > 0 {
			q.Set("offset", strconv.Itoa(args.Offset))
		}
		if args.Sort != "" {
			q.Set("sort", args.Sort)
		}
		path := "/api/tasks"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		var resp map[string]any
		if err := s.conn.client.doProject(ctx, http.MethodGet, path, proj, nil, &resp); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(resp)

	case "task_show":
		var args struct {
			ID              string `json:"id"`
			IncludeMessages bool   `json:"include_messages"`
			MessageLimit    int    `json:"message_limit"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return errToolResult(errors.New("id is required"))
		}
		var task model.TaskView
		if err := s.conn.client.do(ctx, http.MethodGet, "/api/tasks/"+url.PathEscape(id), nil, &task); err != nil {
			return errToolResult(err)
		}
		if !args.IncludeMessages {
			return jsonToolResult(task)
		}
		limit := args.MessageLimit
		if limit <= 0 {
			limit = 50
		}
		var conv map[string]any
		path := fmt.Sprintf("/api/tasks/%s/conversation?limit=%d", url.PathEscape(id), limit)
		if err := s.conn.client.do(ctx, http.MethodGet, path, nil, &conv); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(map[string]any{
			"task":     task,
			"messages": conv["messages"],
			"cursor":   conv["cursor"],
		})

	case "task_reply":
		var args struct {
			ID          string   `json:"id"`
			Text        string   `json:"text"`
			ArtifactIDs []string `json:"artifact_ids"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		id := strings.TrimSpace(args.ID)
		if id == "" || strings.TrimSpace(args.Text) == "" {
			return errToolResult(errors.New("id and text are required"))
		}
		body := map[string]any{"text": args.Text}
		if len(args.ArtifactIDs) > 0 {
			body["artifact_ids"] = args.ArtifactIDs
		}
		var task model.TaskView
		if err := s.conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/messages", body, &task); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(task)

	case "task_approve":
		var args struct {
			ID       string `json:"id"`
			DialogID string `json:"dialog_id"`
			Option   *int   `json:"option"`
			Selected *[]int `json:"selected"`
			Text     string `json:"text"`
			Cancel   bool   `json:"cancel"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		id := strings.TrimSpace(args.ID)
		dialogID := strings.TrimSpace(args.DialogID)
		if id == "" || dialogID == "" {
			return errToolResult(errors.New("id and dialog_id are required"))
		}
		choices := 0
		if args.Option != nil {
			choices++
		}
		if args.Selected != nil {
			choices++
		}
		if args.Cancel {
			choices++
		}
		if choices != 1 {
			return errToolResult(errors.New("set exactly one of option, selected or cancel"))
		}
		answer := orchestrator.DialogAnswer{
			DialogID: dialogID,
			Option:   args.Option,
			Text:     args.Text,
			Cancel:   args.Cancel,
		}
		if args.Selected != nil {
			answer.Selected = *args.Selected
		}
		var task model.TaskView
		if err := s.conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/answer", dialogAnswerBody(answer), &task); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(task)

	case "task_stop":
		var args struct {
			ID string `json:"id"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return errToolResult(errors.New("id is required"))
		}
		var task model.TaskView
		if err := s.conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/stop", nil, &task); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(task)

	case "task_done":
		var args struct {
			ID    string `json:"id"`
			Force bool   `json:"force"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return errToolResult(errors.New("id is required"))
		}
		var body any
		if args.Force {
			body = orchestrator.MarkDoneOptions{Force: true}
		}
		var task model.TaskView
		if err := s.conn.client.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/done", body, &task); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(task)

	case "issue_new":
		var args struct {
			Title       string    `json:"title"`
			Description *string   `json:"description"`
			Project     string    `json:"project"`
			Status      *string   `json:"status"`
			Priority    *int      `json:"priority"`
			Labels      *[]string `json:"labels"`
			Assignee    *string   `json:"assignee"`
			ParentID    *string   `json:"parent_id"`
			BlockedBy   *[]string `json:"blocked_by"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		title := strings.TrimSpace(args.Title)
		if title == "" {
			return errToolResult(errors.New("title is required"))
		}
		proj, err := s.resolveProject(ctx, args.Project, true)
		if err != nil {
			return errToolResult(err)
		}
		payload := issueCreatePayload{
			Title:       title,
			Description: args.Description,
			ProjectID:   proj,
			Priority:    args.Priority,
			Labels:      args.Labels,
			Assignee:    args.Assignee,
			ParentID:    args.ParentID,
			BlockedBy:   args.BlockedBy,
		}
		if args.Status != nil {
			st := model.IssueStatus(strings.TrimSpace(*args.Status))
			payload.Status = &st
		}
		if s.conn.isRunToken {
			if taskID := strings.TrimSpace(s.getenv("DELTA_AGENT_TASK_ID")); taskID != "" {
				payload.SourceTaskID = taskID
			}
		}
		var iss model.IssueDetail
		if err := s.conn.client.doProject(ctx, http.MethodPost, "/api/issues", proj, payload, &iss); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(iss)

	case "issue_list":
		var args struct {
			Project  string   `json:"project"`
			Status   []string `json:"status"`
			Priority []int    `json:"priority"`
			Label    []string `json:"label"`
			Assignee []string `json:"assignee"`
			ParentID string   `json:"parent_id"`
			Query    string   `json:"q"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		proj, err := s.resolveProject(ctx, args.Project, true)
		if err != nil {
			return errToolResult(err)
		}
		q := url.Values{}
		if len(args.Status) > 0 {
			q.Set("status", strings.Join(args.Status, ","))
		}
		if len(args.Priority) > 0 {
			parts := make([]string, len(args.Priority))
			for i, p := range args.Priority {
				parts[i] = strconv.Itoa(p)
			}
			q.Set("priority", strings.Join(parts, ","))
		}
		if len(args.Label) > 0 {
			q.Set("label", strings.Join(args.Label, ","))
		}
		if len(args.Assignee) > 0 {
			q.Set("assignee", strings.Join(args.Assignee, ","))
		}
		if args.ParentID != "" {
			q.Set("parent_id", args.ParentID)
		}
		if args.Query != "" {
			q.Set("q", args.Query)
		}
		path := "/api/issues"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		var resp orchestrator.IssueList
		if err := s.conn.client.doProject(ctx, http.MethodGet, path, proj, nil, &resp); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(resp)

	case "project_list":
		var args struct {
			IncludeArchived bool `json:"include_archived"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		path := "/api/projects"
		if args.IncludeArchived {
			path += "?include_archived=1"
		}
		var resp map[string]any
		if err := s.conn.client.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(resp)

	case "artifact_list":
		var args struct {
			Project string `json:"project"`
			TaskID  string `json:"task_id"`
			Type    string `json:"type"`
			Query   string `json:"q"`
			Limit   int    `json:"limit"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		if tid := strings.TrimSpace(args.TaskID); tid != "" {
			var resp map[string]any
			if err := s.conn.client.do(ctx, http.MethodGet, "/api/tasks/"+url.PathEscape(tid)+"/artifacts", nil, &resp); err != nil {
				return errToolResult(err)
			}
			return jsonToolResult(resp)
		}
		proj, err := s.resolveProject(ctx, args.Project, true)
		if err != nil {
			return errToolResult(err)
		}
		q := url.Values{}
		if args.Type != "" {
			q.Set("type", args.Type)
		}
		if args.Query != "" {
			q.Set("q", args.Query)
		}
		if args.Limit > 0 {
			q.Set("limit", strconv.Itoa(args.Limit))
		}
		path := "/api/artifacts"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		var resp map[string]any
		if err := s.conn.client.doProject(ctx, http.MethodGet, path, proj, nil, &resp); err != nil {
			return errToolResult(err)
		}
		return jsonToolResult(resp)

	case "artifact_get":
		var args struct {
			ID         string `json:"id"`
			IncludeRaw *bool  `json:"include_raw"`
		}
		if err := decodeToolArgs(rawArgs, &args); err != nil {
			return errToolResult(err)
		}
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return errToolResult(errors.New("id is required"))
		}
		var art model.Artifact
		if err := s.conn.client.do(ctx, http.MethodGet, "/api/artifacts/"+url.PathEscape(id), nil, &art); err != nil {
			return errToolResult(err)
		}
		res := jsonToolResult(art)
		includeRaw := args.IncludeRaw == nil || *args.IncludeRaw
		if art.Type == model.ArtifactTypeImage && includeRaw {
			data, ct, err := s.conn.client.doRaw(ctx, http.MethodGet, "/api/artifacts/"+url.PathEscape(id)+"/raw", "", nil)
			if err != nil {
				return errToolResult(err)
			}
			mimeType := art.MIME
			if mimeType == "" {
				mimeType, _, _ = strings.Cut(ct, ";")
				mimeType = strings.TrimSpace(mimeType)
			}
			if mimeType == "" {
				mimeType = "application/octet-stream"
			}
			res.Content = append(res.Content, mcpContent{
				Type:     "image",
				Data:     base64.StdEncoding.EncodeToString(data),
				MIMEType: mimeType,
			})
		}
		return res
	}
	return errToolResult(errors.New("unknown tool: " + name))
}

func (s *mcpServer) listArtifactResources(ctx context.Context) ([]mcpResource, error) {
	proj, err := s.resolveProject(ctx, "", true)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Artifacts []model.ArtifactSummary `json:"artifacts"`
	}
	if err := s.conn.client.doProject(ctx, http.MethodGet, "/api/artifacts", proj, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]mcpResource, 0, len(resp.Artifacts))
	for _, a := range resp.Artifacts {
		mimeType := "text/html"
		if a.Type == model.ArtifactTypeImage {
			if a.MIME != "" {
				mimeType = a.MIME
			} else {
				mimeType = "application/octet-stream"
			}
		}
		out = append(out, mcpResource{
			URI:         mcpArtifactURIPrefix + a.ID,
			Name:        a.Title,
			Description: a.Description,
			MIMEType:    mimeType,
		})
	}
	return out, nil
}

func (s *mcpServer) readArtifactResource(ctx context.Context, uri string) ([]mcpResourceContent, error) {
	id, ok := strings.CutPrefix(strings.TrimSpace(uri), mcpArtifactURIPrefix)
	if !ok || id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\?#") {
		return nil, invalidURIError{msg: "invalid artifact URI; expected " + mcpArtifactURITemplate}
	}
	var art model.Artifact
	if err := s.conn.client.do(ctx, http.MethodGet, "/api/artifacts/"+url.PathEscape(id), nil, &art); err != nil {
		return nil, err
	}
	if art.Type == model.ArtifactTypeImage {
		data, ct, err := s.conn.client.doRaw(ctx, http.MethodGet, "/api/artifacts/"+url.PathEscape(id)+"/raw", "", nil)
		if err != nil {
			return nil, err
		}
		mimeType := art.MIME
		if mimeType == "" {
			mimeType, _, _ = strings.Cut(ct, ";")
			mimeType = strings.TrimSpace(mimeType)
		}
		return []mcpResourceContent{{
			URI:      mcpArtifactURIPrefix + art.ID,
			MIMEType: mimeType,
			Blob:     base64.StdEncoding.EncodeToString(data),
		}}, nil
	}
	return []mcpResourceContent{{
		URI:      mcpArtifactURIPrefix + art.ID,
		MIMEType: "text/html",
		Text:     art.HTML,
	}}, nil
}

func isKnownMCPTool(name string) bool {
	for _, t := range mcpTools() {
		if t.Name == name {
			return true
		}
	}
	return false
}

func mcpTools() []mcpToolDef {
	ro := mcpToolAnnotations{ReadOnlyHint: true}
	rw := mcpToolAnnotations{ReadOnlyHint: false}
	return []mcpToolDef{
		{
			Name:        "task_new",
			Description: "Create (and by default queue for autostart) a Platform task.",
			Annotations: rw,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"title", "prompt"},
				"properties": map[string]any{
					"title":           map[string]any{"type": "string", "description": "Short task title."},
					"prompt":          map[string]any{"type": "string", "description": "Task brief."},
					"project":         map[string]any{"type": "string", "description": "Project id, name or path (defaults to configured project)."},
					"repo_path":       map[string]any{"type": "string"},
					"agent_kind":      map[string]any{"type": "string", "description": "Agent kind such as claude, codex, opencode or agy."},
					"agent_model":     map[string]any{"type": "string", "description": "Model id, or a family for its newest version at the task's start (claude-opus,newest)."},
					"agent_effort":    map[string]any{"type": "string"},
					"agent_account":   map[string]any{"type": "string"},
					"permission_mode": map[string]any{"type": "string", "enum": []string{"cli", "read_only", "ask", "edit", "sandbox", "full"}},
					"template_id":     map[string]any{"type": "string"},
					"issue_id":        map[string]any{"type": "string"},
					"parent_id":       map[string]any{"type": "string"},
					"depends_on":      map[string]any{"type": "string"},
					"rubric_id":       map[string]any{"type": "string"},
					"worktree":        map[string]any{"type": "boolean"},
					"autostart":       map[string]any{"type": "boolean"},
					"artifact_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"sandbox": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"description":          "What the task changes about its project's sandbox; refused in a project without one. An agent can only give a task hosts its own task reaches and limits no higher than its own.",
						"properties": map[string]any{
							"hosts":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Hosts on top of the project's, such as api.example.com or db.internal:5432."},
							"only_hosts": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "No more than these of all the hosts; an empty list is none. Leave out to keep them all."},
							"cpus":       map[string]any{"type": "string", "description": "Number of CPUs, such as 2 or 1.5."},
							"memory":     map[string]any{"type": "string", "description": "Memory, such as 4G or 512M."},
						},
					},
				},
			},
		},
		{
			Name:        "task_list",
			Description: "List tasks with optional status, agent, repository or search filters.",
			Annotations: ro,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project":    map[string]any{"type": "string", "description": "Project id, name or path."},
					"all":        map[string]any{"type": "boolean", "description": "Ignore default project scope."},
					"status":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"agent_kind": map[string]any{"type": "string"},
					"profile_id": map[string]any{"type": "string", "description": "Archived named agent the tasks ran as."},
					"repo":       map[string]any{"type": "string"},
					"q":          map[string]any{"type": "string"},
					"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 500},
					"offset":     map[string]any{"type": "integer", "minimum": 0},
					"sort":       map[string]any{"type": "string", "enum": []string{"asc", "desc"}},
				},
			},
		},
		{
			Name:        "task_show",
			Description: "Fetch full details for a task, including its active dialog (with dialog_id) when needs_input, rubric checks, checks and subtasks.",
			Annotations: ro,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":               map[string]any{"type": "string", "description": "Task id."},
					"include_messages": map[string]any{"type": "boolean", "description": "Also fetch recent conversation messages."},
					"message_limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": 500},
				},
			},
		},
		{
			Name:        "task_reply",
			Description: "Send a follow-up message to a task's agent.",
			Annotations: rw,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "text"},
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"text":         map[string]any{"type": "string"},
					"artifact_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			Name:        "task_approve",
			Description: "Answer a task's active needs_input dialog using dialog_id from task_show. Human-gated: refused for agent run tokens.",
			Annotations: rw,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "dialog_id"},
				"properties": map[string]any{
					"id":        map[string]any{"type": "string"},
					"dialog_id": map[string]any{"type": "string", "description": "Dialog fingerprint from task_show."},
					"option":    map[string]any{"type": "integer", "minimum": 0, "description": "Single-choice 0-based option index."},
					"selected":  map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 0}, "description": "Multi-select 0-based option indexes."},
					"text":      map[string]any{"type": "string", "description": "Optional free text for an input option."},
					"cancel":    map[string]any{"type": "boolean", "description": "Dismiss the dialog with Esc."},
				},
			},
		},
		{
			Name:        "task_stop",
			Description: "Stop a running or starting task. Agent run tokens may only stop tasks their own task created.",
			Annotations: rw,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "task_done",
			Description: "Mark a task done. Human-gated: refused for agent run tokens. Incomplete rubrics fail with rubric_incomplete unless force is true.",
			Annotations: rw,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":    map[string]any{"type": "string"},
					"force": map[string]any{"type": "boolean", "description": "Override incomplete rubric checks (recorded on the task)."},
				},
			},
		},
		{
			Name:        "issue_new",
			Description: "Create an issue in a project.",
			Annotations: rw,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"title"},
				"properties": map[string]any{
					"title":       map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
					"project":     map[string]any{"type": "string"},
					"status":      map[string]any{"type": "string", "enum": []string{"triage", "deferred", "backlog", "todo", "in_progress", "in_review", "done", "cancelled"}},
					"priority":    map[string]any{"type": "integer", "minimum": 0, "maximum": 4, "description": "0=none, 1=urgent, 2=high, 3=medium, 4=low."},
					"labels":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"assignee":    map[string]any{"type": "string", "description": "me, or a user id."},
					"parent_id":   map[string]any{"type": "string"},
					"blocked_by":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			Name:        "issue_list",
			Description: "List issues in a project with optional filters.",
			Annotations: ro,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project":   map[string]any{"type": "string"},
					"status":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"priority":  map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 0, "maximum": 4}},
					"label":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"assignee":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"parent_id": map[string]any{"type": "string", "description": "Parent issue id/identifier, or 'none' for top-level."},
					"q":         map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "project_list",
			Description: "List projects accessible with the current credential.",
			Annotations: ro,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"include_archived": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        "artifact_list",
			Description: "List artifacts for a project or for a specific task.",
			Annotations: ro,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project": map[string]any{"type": "string"},
					"task_id": map[string]any{"type": "string"},
					"type":    map[string]any{"type": "string"},
					"q":       map[string]any{"type": "string"},
					"limit":   map[string]any{"type": "integer", "minimum": 1},
				},
			},
		},
		{
			Name:        "artifact_get",
			Description: "Fetch an artifact by id (returns metadata and HTML body; for image artifacts, also returns an image content block).",
			Annotations: ro,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"include_raw": map[string]any{"type": "boolean", "description": "For image artifacts, include base64 image content (default true)."},
				},
			},
		},
	}
}
